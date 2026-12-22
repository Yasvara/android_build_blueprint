// Copyright 2014 Google Inc. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package blueprint

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
)

var (
	defaultEscaper = strings.NewReplacer(
		"\n", "$\n")
	inputEscaper = strings.NewReplacer(
		"\n", "$\n",
		" ", "$ ")
	outputEscaper = strings.NewReplacer(
		"\n", "$\n",
		" ", "$ ",
		":", "$:")
)

// ninjaString contains the parsed result of a string that can contain references to variables (e.g. $cflags) that will
// be propagated to the build.ninja file.  For literal strings with no variable references, the variables field will be
// nil. For strings with variable references str contains the original, unparsed string, and variables contains a
// pointer to a list of references, each with a span of bytes they should replace and a Variable interface.
type ninjaString struct {
	str       string
	variables *[]variableReference
}

// variableReference contains information about a single reference to a variable (e.g. $cflags) inside a parsed
// ninjaString.  start and end are int32 to reduce memory usage.  A nil variable is a special case of an inserted '$'
// at the beginning of the string to handle leading whitespace that must not be stripped by ninja.
type variableReference struct {
	// start is the offset of the '$' character from the beginning of the unparsed string.
	start int32

	// end is the offset of the character _after_ the final character of the variable name (or '}' if using the
	//'${}'  syntax)
	end int32

	variable Variable
}

type scope interface {
	LookupVariable(name string) (Variable, error)
	IsRuleVisible(rule Rule) bool
	IsPoolVisible(pool Pool) bool
}

func simpleNinjaString(str string) *ninjaString {
	return &ninjaString{str: str}
}

func isNinjaVarChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '_' || c == '-'
}

// parseNinjaString parses an unescaped ninja string (i.e. all $<something>
// occurrences are expected to be variables or $$) and returns a *ninjaString
// that contains the original string and a list of the referenced variables.
func parseNinjaString(scope scope, str string) (*ninjaString, error) {
	ninjaString, str, err := parseNinjaOrSimpleString(scope, str)
	if err != nil {
		return nil, err
	}
	if ninjaString != nil {
		return ninjaString, nil
	}
	return simpleNinjaString(str), nil
}

// parseNinjaOrSimpleString parses an unescaped ninja string (i.e. all $<something>
// occurrences are expected to be variables or $$) and returns either a *ninjaString
// if the string contains ninja variable references, or the original string and nil
// for the *ninjaString if it doesn't.
func parseNinjaOrSimpleString(scope scope, str string) (*ninjaString, string, error) {
	firstDollar := strings.IndexByte(str, '$')
	if firstDollar < 0 {
		if len(str) > 0 && str[0] == ' ' {
			str = "$" + str
		}
		return nil, str, nil
	}

	var variableReferences []variableReference
	if str[0] == ' ' {
		capHint := 1 + strings.Count(str[firstDollar:], "$")
		variableReferences = make([]variableReference, 1, capHint)
		variableReferences[0] = variableReference{start: 0, end: 1, variable: nil}
	}

	i := firstDollar
	for {
		// str[i] == '$'
		varStart := i
		i++
		if i == len(str) {
			return nil, "", fmt.Errorf("unexpected end of string after '$'")
		}

		c := str[i]
		switch {
		case isNinjaVarChar(c):
			varNameStart := i
			i++
			for i < len(str) && isNinjaVarChar(str[i]) {
				i++
			}
			v, err := scope.LookupVariable(str[varNameStart:i])
			if err != nil {
				if i == len(str) {
					return nil, "", err
				}
				return nil, "", fmt.Errorf("error parsing ninja string %q: %s", str, err)
			}
			if variableReferences == nil {
				capHint := 1 + strings.Count(str[i:], "$")
				variableReferences = make([]variableReference, 0, capHint)
			}
			variableReferences = append(variableReferences, variableReference{
				start:    int32(varStart),
				end:      int32(i),
				variable: v,
			})
			if i == len(str) {
				goto done
			}
			if str[i] == '$' {
				continue
			}
			// str[i] is a non-var, non-'$' byte; advance past it before searching for next '$'.
			i++

		case c == '$':
			// Just a "$$". Advance past the second '$'.
			i++

		case c == '{':
			varNameStart := i + 1
			i++
			for i < len(str) {
				b := str[i]
				if isNinjaVarChar(b) || b == '.' {
					i++
					continue
				}
				if b == '}' {
					if varNameStart == i {
						return nil, "", fmt.Errorf("error parsing ninja string %q: empty variable name at byte offset %d", str, i)
					}
					v, err := scope.LookupVariable(str[varNameStart:i])
					if err != nil {
						return nil, "", fmt.Errorf("error parsing ninja string %q: %s", str, err)
					}
					if variableReferences == nil {
						capHint := 1 + strings.Count(str[i+1:], "$")
						variableReferences = make([]variableReference, 0, capHint)
					}
					variableReferences = append(variableReferences, variableReference{
						start:    int32(varStart),
						end:      int32(i + 1),
						variable: v,
					})
					i++
					goto nextDollar
				}
				return nil, "", fmt.Errorf("error parsing ninja string %q: invalid character in variable name at byte offset %d", str, i)
			}
			return nil, "", fmt.Errorf("unexpected end of string in variable name")

		default:
			return nil, "", fmt.Errorf("error parsing ninja string %q: invalid character after '$' at byte offset %d", str, i)
		}

	nextDollar:
		if i >= len(str) {
			break
		}
		next := strings.IndexByte(str[i:], '$')
		if next < 0 {
			break
		}
		i += next
	}

done:
	result := &ninjaString{
		str: str,
	}
	if len(variableReferences) > 0 {
		refs := variableReferences
		result.variables = &refs
	}
	return result, "", nil
}

// parseNinjaStrings converts a list of strings to *ninjaStrings by finding the references
// to ninja variables contained in the strings.
func parseNinjaStrings(scope scope, strs []string) ([]*ninjaString,
	error) {

	if len(strs) == 0 {
		return nil, nil
	}
	result := make([]*ninjaString, len(strs))
	for i, str := range strs {
		ninjaStr, err := parseNinjaString(scope, str)
		if err != nil {
			return nil, fmt.Errorf("error parsing element %d: %s", i, err)
		}
		result[i] = ninjaStr
	}
	return result, nil
}

// parseNinjaOrSimpleStrings splits a list of strings into *ninjaStrings if they have ninja
// variable references or a list of strings if they don't.  If none of the input strings contain
// ninja variable references (a very common case) then it returns the unmodified input slice as
// the output slice.
func parseNinjaOrSimpleStrings(scope scope, strs []string) ([]*ninjaString, []string, error) {
	if len(strs) == 0 {
		return nil, strs, nil
	}

	// allSimpleStrings is true until the first time a string with ninja variable references is found.
	allSimpleStrings := true
	var simpleStrings []string
	var ninjaStrings []*ninjaString

	for i, str := range strs {
		ninjaStr, simpleStr, err := parseNinjaOrSimpleString(scope, str)
		if err != nil {
			return nil, nil, fmt.Errorf("error parsing element %d: %s", i, err)
		} else if ninjaStr != nil {
			ninjaStrings = append(ninjaStrings, ninjaStr)
			if allSimpleStrings && i > 0 {
				// If all previous strings had no ninja variable references then they weren't copied into
				// simpleStrings to avoid allocating it if the input slice is reused as the output.  Allocate
				// simpleStrings and copy all the previous strings into it.
				simpleStrings = make([]string, i, len(strs))
				copy(simpleStrings, strs[:i])
			}
			allSimpleStrings = false
		} else {
			if !allSimpleStrings {
				// Only copy into the output slice if at least one string with ninja variable references
				// was found.  Skipped strings will be copied the first time a string with ninja variable
				// is found.
				simpleStrings = append(simpleStrings, simpleStr)
			}
		}
	}
	if allSimpleStrings {
		// None of the input strings had ninja variable references, return the input slice as the output.
		return nil, strs, nil
	}
	return ninjaStrings, simpleStrings, nil
}

// writeEscapedDefault writes s to w, escaping '\n' as "$\n" without allocations.
func writeEscapedDefault(w io.StringWriter, s string) {
	idx := strings.IndexByte(s, '\n')
	if idx < 0 {
		if len(s) > 0 {
			_, _ = w.WriteString(s)
		}
		return
	}
	for {
		if idx > 0 {
			_, _ = w.WriteString(s[:idx])
		}
		_, _ = w.WriteString("$\n")
		s = s[idx+1:]
		idx = strings.IndexByte(s, '\n')
		if idx < 0 {
			if len(s) > 0 {
				_, _ = w.WriteString(s)
			}
			return
		}
	}
}

// escapeDefaultString escapes '\n' as "$\n", returning s unchanged with zero
// allocations when no newline is present.
func escapeDefaultString(s string) string {
	if strings.IndexByte(s, '\n') < 0 {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s) + 4)
	writeEscapedDefault(&sb, s)
	return sb.String()
}

// writeEscapedInput writes s to w, escaping '\n' as "$\n" and ' ' as "$ "
// without allocations or generic replacer trie lookups.
func writeEscapedInput(w io.StringWriter, s string) {
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			if i > start {
				_, _ = w.WriteString(s[start:i])
			}
			_, _ = w.WriteString("$ ")
			start = i + 1
		case '\n':
			if i > start {
				_, _ = w.WriteString(s[start:i])
			}
			_, _ = w.WriteString("$\n")
			start = i + 1
		}
	}
	if start < len(s) {
		_, _ = w.WriteString(s[start:])
	}
}

// writeEscapedOutput writes s to w, escaping '\n' as "$\n", ' ' as "$ ",
// and ':' as "$:" without allocations or generic replacer trie lookups.
func writeEscapedOutput(w io.StringWriter, s string) {
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			if i > start {
				_, _ = w.WriteString(s[start:i])
			}
			_, _ = w.WriteString("$ ")
			start = i + 1
		case ':':
			if i > start {
				_, _ = w.WriteString(s[start:i])
			}
			_, _ = w.WriteString("$:")
			start = i + 1
		case '\n':
			if i > start {
				_, _ = w.WriteString(s[start:i])
			}
			_, _ = w.WriteString("$\n")
			start = i + 1
		}
	}
	if start < len(s) {
		_, _ = w.WriteString(s[start:])
	}
}

func (n *ninjaString) Value(nameTracker *nameTracker) string {
	if n.variables == nil || len(*n.variables) == 0 {
		return escapeDefaultString(n.str)
	}
	var str strings.Builder
	str.Grow(len(n.str) + len(*n.variables)*16)
	n.writeDefault(&str, nameTracker)
	return str.String()
}

func (n *ninjaString) writeDefault(w io.StringWriter, nameTracker *nameTracker) {
	if n.variables == nil || len(*n.variables) == 0 {
		writeEscapedDefault(w, n.str)
		return
	}

	i := 0
	for _, v := range *n.variables {
		if int(v.start) > i {
			writeEscapedDefault(w, n.str[i:v.start])
		}
		if v.variable == nil {
			_, _ = w.WriteString("$ ")
		} else {
			_, _ = w.WriteString("${")
			_, _ = w.WriteString(nameTracker.Variable(v.variable))
			_, _ = w.WriteString("}")
		}
		i = int(v.end)
	}
	if i < len(n.str) {
		writeEscapedDefault(w, n.str[i:])
	}
}

func (n *ninjaString) writeInput(w io.StringWriter, nameTracker *nameTracker) {
	if n.variables == nil || len(*n.variables) == 0 {
		writeEscapedInput(w, n.str)
		return
	}

	i := 0
	for _, v := range *n.variables {
		if int(v.start) > i {
			writeEscapedInput(w, n.str[i:v.start])
		}
		if v.variable == nil {
			_, _ = w.WriteString("$ ")
		} else {
			_, _ = w.WriteString("${")
			_, _ = w.WriteString(nameTracker.Variable(v.variable))
			_, _ = w.WriteString("}")
		}
		i = int(v.end)
	}
	if i < len(n.str) {
		writeEscapedInput(w, n.str[i:])
	}
}

func (n *ninjaString) writeOutput(w io.StringWriter, nameTracker *nameTracker) {
	if n.variables == nil || len(*n.variables) == 0 {
		writeEscapedOutput(w, n.str)
		return
	}

	i := 0
	for _, v := range *n.variables {
		if int(v.start) > i {
			writeEscapedOutput(w, n.str[i:v.start])
		}
		if v.variable == nil {
			_, _ = w.WriteString("$ ")
		} else {
			_, _ = w.WriteString("${")
			_, _ = w.WriteString(nameTracker.Variable(v.variable))
			_, _ = w.WriteString("}")
		}
		i = int(v.end)
	}
	if i < len(n.str) {
		writeEscapedOutput(w, n.str[i:])
	}
}

func (n *ninjaString) ValueWithEscaper(w io.StringWriter, nameTracker *nameTracker, escaper *strings.Replacer) {
	switch escaper {
	case defaultEscaper:
		n.writeDefault(w, nameTracker)
		return
	case inputEscaper:
		n.writeInput(w, nameTracker)
		return
	case outputEscaper:
		n.writeOutput(w, nameTracker)
		return
	}

	if n.variables == nil || len(*n.variables) == 0 {
		w.WriteString(escaper.Replace(n.str))
		return
	}

	i := 0
	for _, v := range *n.variables {
		w.WriteString(escaper.Replace(n.str[i:v.start]))
		if v.variable == nil {
			w.WriteString("$ ")
		} else {
			w.WriteString("${")
			w.WriteString(nameTracker.Variable(v.variable))
			w.WriteString("}")
		}
		i = int(v.end)
	}
	w.WriteString(escaper.Replace(n.str[i:len(n.str)]))
}

func (n *ninjaString) Eval(variables map[Variable]*ninjaString) (string, error) {
	if n.variables == nil || len(*n.variables) == 0 {
		return n.str, nil
	}

	w := &strings.Builder{}
	i := 0
	for _, v := range *n.variables {
		w.WriteString(n.str[i:v.start])
		if v.variable == nil {
			w.WriteString(" ")
		} else {
			variable, ok := variables[v.variable]
			if !ok {
				return "", fmt.Errorf("no such global variable: %s", v.variable)
			}
			value, err := variable.Eval(variables)
			if err != nil {
				return "", err
			}
			w.WriteString(value)
		}
		i = int(v.end)
	}
	w.WriteString(n.str[i:len(n.str)])
	return w.String(), nil
}

func (n *ninjaString) Variables() []Variable {
	if n.variables == nil || len(*n.variables) == 0 {
		return nil
	}

	variables := make([]Variable, 0, len(*n.variables))
	for _, v := range *n.variables {
		if v.variable != nil {
			variables = append(variables, v.variable)
		}
	}
	return variables
}

func validateNinjaName(name string) error {
	for i, r := range name {
		valid := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			(r == '_') ||
			(r == '-') ||
			(r == '.')
		if !valid {

			return fmt.Errorf("%q contains an invalid Ninja name character "+
				"%q at byte offset %d", name, r, i)
		}
	}
	return nil
}

func toNinjaName(name string) string {
	ret := bytes.Buffer{}
	ret.Grow(len(name))
	for _, r := range name {
		valid := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			(r == '_') ||
			(r == '-') ||
			(r == '.')
		if valid {
			ret.WriteRune(r)
		} else {
			// TODO(jeffrygaston): do escaping so that toNinjaName won't ever output duplicate
			// names for two different input names
			ret.WriteRune('_')
		}
	}

	return ret.String()
}

var builtinRuleArgs = []string{"out", "in", "in_newline"}

func validateArgName(argName string) error {
	err := validateNinjaName(argName)
	if err != nil {
		return err
	}

	// We only allow globals within the rule's package to be used as rule
	// arguments.  A global in another package can always be mirrored into
	// the rule's package by defining a new variable, so this doesn't limit
	// what's possible.  This limitation prevents situations where a Build
	// invocation in another package must use the rule-defining package's
	// import name for a 3rd package in order to set the rule's arguments.
	if strings.ContainsRune(argName, '.') {
		return fmt.Errorf("%q contains a '.' character", argName)
	}

	if argName == "tags" {
		return fmt.Errorf("\"tags\" is a reserved argument name")
	}

	for _, builtin := range builtinRuleArgs {
		if argName == builtin {
			return fmt.Errorf("%q conflicts with Ninja built-in", argName)
		}
	}

	return nil
}

func validateArgNames(argNames []string) error {
	for _, argName := range argNames {
		err := validateArgName(argName)
		if err != nil {
			return err
		}
	}

	return nil
}

func ninjaStringsEqual(a, b *ninjaString) bool {
	return a.str == b.str &&
		(a.variables == nil) == (b.variables == nil) &&
		(a.variables == nil ||
			slices.Equal(*a.variables, *b.variables))
}
