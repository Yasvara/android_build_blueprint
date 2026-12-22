// Copyright 2026 Google Inc. All rights reserved.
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
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/blueprint/pathtools"
)

type benchModule struct {
	ModuleBase
	SimpleName
	properties struct {
		Num_actions *int64
	}
}

func newBenchModule() (Module, []interface{}) {
	m := &benchModule{}
	return m, []interface{}{&m.SimpleName.Properties, &m.properties}
}

func (m *benchModule) GenerateBuildActions(ctx ModuleContext) {
	name := ctx.ModuleName()
	rule := ctx.Rule(pctx, "cc", RuleParams{
		Command:     "clang++ -c $cflags $in -o $out",
		Description: "clang++ $out",
		CommandDeps: []string{"prebuilts/clang/host/linux-x86/clang-r547379/bin/clang++"},
	}, "cflags", "cFlagsExtra", "depfile")
	n := 20
	if m.properties.Num_actions != nil {
		n = int(*m.properties.Num_actions)
	}
	orderOnly := []string{
		"out/soong/.intermediates/frameworks/base/framework-res/android_common/gen/R.stamp",
		"out/soong/.intermediates/system/core/libcutils/libcutils_headers/android_arm64_armv8-a_static/gen.stamp",
	}
	for i := 0; i < n; i++ {
		out := fmt.Sprintf("out/soong/.intermediates/packages/apps/%s/android_arm64_armv8-a_shared/obj/src/file_%03d.o", name, i)
		in := fmt.Sprintf("packages/apps/%s/src/file_%03d.cpp", name, i)
		ctx.Build(pctx, BuildParams{
			Rule:        rule,
			Description: fmt.Sprintf("clang++ %s/src/file_%03d.cpp", name, i),
			Outputs:     []string{out},
			Inputs:      []string{in},
			Implicits: []string{
				fmt.Sprintf("packages/apps/%s/include/common.h", name),
				fmt.Sprintf("packages/apps/%s/include/file_%03d.h", name, i),
				"system/core/include/cutils/log.h",
			},
			OrderOnly: orderOnly,
			Args: map[string]string{
				"cflags":      "-O2 -Wall -Werror -fno-exceptions -std=c++20 -DANDROID -Ipackages/apps/" + name + "/include",
				"cFlagsExtra": "-fPIC -mbranch-protection=standard",
			},
		})
	}
}

type benchConfig struct{}

func (benchConfig) IsActionSandboxedBuild() bool      { return false }
func (benchConfig) UsesExtraDevBuildRbeActions() bool { return false }

func setupBenchContext(tb testing.TB, numModules, actionsPerModule int) *Context {
	tb.Helper()
	ctx := NewContext()
	ctx.RegisterModuleType("bench_cc", newBenchModule)

	var bp bytes.Buffer
	for i := 0; i < numModules; i++ {
		fmt.Fprintf(&bp, "bench_cc {\n\tname: \"mod_%04d\",\n\tnum_actions: %d,\n}\n", i, actionsPerModule)
	}

	ctx.MockFileSystem(map[string][]byte{
		"Android.bp": bp.Bytes(),
	})

	cfg := benchConfig{}
	_, errs := ctx.ParseBlueprintsFiles("Android.bp", cfg)
	if len(errs) > 0 {
		tb.Fatalf("ParseBlueprintsFiles failed: %v", errs)
	}
	_, errs = ctx.ResolveDependencies(cfg)
	if len(errs) > 0 {
		tb.Fatalf("ResolveDependencies failed: %v", errs)
	}
	_, errs = ctx.PrepareBuildActions(cfg)
	if len(errs) > 0 {
		tb.Fatalf("PrepareBuildActions failed: %v", errs)
	}
	return ctx
}

func BenchmarkNinjaWriterBuild(b *testing.B) {
	outputs := []string{"out/soong/.intermediates/packages/apps/Settings/android_arm64_armv8-a_shared/obj/src/main.o"}
	implicitOuts := []string{"out/soong/.intermediates/packages/apps/Settings/android_arm64_armv8-a_shared/obj/src/main.o.d"}
	explicitDeps := []string{"packages/apps/Settings/src/main.cpp"}
	implicitDeps := []string{
		"prebuilts/clang/host/linux-x86/clang-r547379/bin/clang++",
		"packages/apps/Settings/include/common.h",
		"packages/apps/Settings/include/main.h",
		"system/core/include/cutils/log.h",
		"bionic/libc/include/stdlib.h",
	}
	orderOnlyDeps := []string{
		"out/soong/.intermediates/frameworks/base/framework-res/android_common/gen/R.stamp",
		"out/soong/.intermediates/system/core/libcutils/libcutils_headers/gen.stamp",
	}

	// Measure bytes written per op.
	var measureBuf bytes.Buffer
	mw := newNinjaWriter(&measureBuf)
	if err := mw.Build("", "g.bench.cc", nil, nil, nil, nil, nil, nil,
		outputs, implicitOuts, explicitDeps, implicitDeps, orderOnlyDeps, nil, nil); err != nil {
		b.Fatal(err)
	}
	_ = mw.ScopedAssign("description", "clang++ packages/apps/Settings/src/main.cpp")
	_ = mw.ScopedAssign("cflags", "-O2 -Wall -Werror -fno-exceptions -std=c++20 -DANDROID -Ipackages/apps/Settings/include")
	_ = mw.BlankLine()
	b.SetBytes(int64(measureBuf.Len()))

	bw := bufio.NewWriterSize(io.Discard, 16*1024*1024)
	nw := newNinjaWriter(bw)

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := nw.Build("", "g.bench.cc", nil, nil, nil, nil, nil, nil,
			outputs, implicitOuts, explicitDeps, implicitDeps, orderOnlyDeps, nil, nil); err != nil {
			b.Fatal(err)
		}
		if err := nw.ScopedAssign("description", "clang++ packages/apps/Settings/src/main.cpp"); err != nil {
			b.Fatal(err)
		}
		if err := nw.ScopedAssign("cflags", "-O2 -Wall -Werror -fno-exceptions -std=c++20 -DANDROID -Ipackages/apps/Settings/include"); err != nil {
			b.Fatal(err)
		}
		if err := nw.BlankLine(); err != nil {
			b.Fatal(err)
		}
	}
	_ = bw.Flush()
}

func BenchmarkBuildDefWriteTo(b *testing.B) {
	ctx := setupBenchContext(b, 1, 1)
	var bd *buildDef
	for m := range ctx.iterateAllVariants() {
		bd = m.actionDefs.buildDefs[0]
		break
	}

	var measureBuf bytes.Buffer
	mw := newNinjaWriter(&measureBuf)
	if err := bd.WriteTo(mw, ctx.nameTracker); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(measureBuf.Len()))

	bw := bufio.NewWriterSize(io.Discard, 16*1024*1024)
	nw := newNinjaWriter(bw)

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := bd.WriteTo(nw, ctx.nameTracker); err != nil {
			b.Fatal(err)
		}
	}
	_ = bw.Flush()
}

func BenchmarkWriteBuildFileSharded(b *testing.B) {
	ctx := setupBenchContext(b, 500, 20)
	dir := b.TempDir()
	ctx.SetSrcDir(dir)
	// Use real OsFs for shard file I/O.
	ctx.fs = pathtools.OsFs
	ninjaFile := "build.ninja"

	// Warm up once and measure total bytes across main + 10 shard files.
	mainPath := filepath.Join(dir, ninjaFile)
	writeOnce := func() error {
		f, err := os.OpenFile(mainPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
		if err != nil {
			return err
		}
		defer f.Close()
		bw := bufio.NewWriterSize(f, 16*1024*1024)
		if err := ctx.WriteBuildFile(bw, true, ninjaFile); err != nil {
			return err
		}
		return bw.Flush()
	}
	if err := writeOnce(); err != nil {
		b.Fatal(err)
	}
	var totalBytes int64
	if st, err := os.Stat(mainPath); err == nil {
		totalBytes += st.Size()
	}
	for _, sf := range GetNinjaShardFiles(ninjaFile) {
		if st, err := os.Stat(filepath.Join(dir, sf)); err == nil {
			totalBytes += st.Size()
		}
	}
	b.SetBytes(totalBytes)

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := writeOnce(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestWriteBuildFileShardedDeterministicHash(t *testing.T) {
	ctx := setupBenchContext(t, 50, 5)
	dir := t.TempDir()
	ctx.SetSrcDir(dir)
	ctx.fs = pathtools.OsFs
	ninjaFile := "build.ninja"

	runHash := func() [32]byte {
		mainPath := filepath.Join(dir, ninjaFile)
		f, err := os.OpenFile(mainPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
		if err != nil {
			t.Fatal(err)
		}
		bw := bufio.NewWriterSize(f, 16*1024*1024)
		if err := ctx.WriteBuildFile(bw, true, ninjaFile); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := bw.Flush(); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()

		h := sha256.New()
		data, err := os.ReadFile(mainPath)
		if err != nil {
			t.Fatal(err)
		}
		h.Write(data)
		for _, sf := range GetNinjaShardFiles(ninjaFile) {
			sd, err := os.ReadFile(filepath.Join(dir, sf))
			if err != nil {
				t.Fatal(err)
			}
			h.Write(sd)
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		return sum
	}

	h1 := runHash()
	h2 := runHash()
	if h1 != h2 {
		t.Fatalf("non-deterministic output: %x != %x", h1, h2)
	}
	t.Logf("sharded_output_sha256=%x", h1)
}
