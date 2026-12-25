// Command mmtrdown converts MH Wilds .mmtr materials from format v5 to v4.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	exe, _ := os.Executable()
	refPath := flag.String("ref", "", "v4 original to take the layout from")
	outDir := flag.String("o", "v4", "output folder")
	dxcDir := flag.String("dxc", filepath.Dir(exe), "folder holding dxcompiler.dll and dxil.dll")
	flag.Usage = func() {
		fmt.Fprintln(
			os.Stderr,
			"usage: mmtrdown [-ref original_v4.mmtr] [-o folder] [-dxc folder] <file or folder>...",
		)
		flag.PrintDefaults()
	}

	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	if err := run(flag.Args(), *refPath, *outDir, *dxcDir); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string, refPath, outDir, dxcDir string) error {
	var files []string

	for _, a := range args {
		info, err := os.Stat(a)
		if err != nil {
			return err
		}

		if !info.IsDir() {
			files = append(files, a)
			continue
		}

		entries, err := os.ReadDir(a)
		if err != nil {
			return err
		}

		for _, e := range entries {
			if !e.IsDir() && strings.Contains(e.Name(), ".mmtr.") {
				files = append(files, filepath.Join(a, e.Name()))
			}
		}
	}

	var prof *profile

	if refPath != "" {
		ref, err := os.ReadFile(refPath)
		if err != nil {
			return err
		}

		p, err := refProfile(ref)
		if err != nil {
			return err
		}

		prof = &p
	}

	d, err := loadDXC(dxcDir)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	failed, seen := 0, map[string]bool{}

	for _, f := range files {
		name := filepath.Base(f)
		dst := filepath.Join(outDir, name)
		fail := func(err error) {
			failed++

			fmt.Printf("\r%s: FAILED: %v\n", name, err)
		}

		src, err := os.ReadFile(f)
		if err != nil {
			fail(err)
			continue
		}

		if len(src) > 6 && string(src[:4]) == "SDF\x00" && le.Uint16(src[4:]) == 4 {
			fmt.Printf("%s: already v4, skipped\n", name)
			continue
		}

		in, _ := os.Stat(f)
		if out, err := os.Stat(dst); err == nil && os.SameFile(in, out) {
			fail(errors.New("output would overwrite the input; choose another -o folder"))
			continue
		}

		if seen[name] {
			fail(errors.New("another input has the same name"))
			continue
		}

		seen[name] = true

		result, changed, err := convert(d, src, prof, func(done, total int) {
			fmt.Printf("\r%s: %d/%d", name, done, total)
		})
		if err == nil {
			err = os.WriteFile(dst, result, 0o644)
		}

		if err != nil {
			fail(err)
			continue
		}

		fmt.Printf("\r%s: converted, %d shaders rewritten -> %s\n", name, changed, dst)
	}

	if failed > 0 {
		return fmt.Errorf("%d of %d files failed", failed, len(files))
	}

	return nil
}
