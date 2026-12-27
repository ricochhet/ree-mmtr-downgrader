// Command mmtrdown converts MH Wilds .mmtr materials from format v5 to v4.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const builtIn = "no reference, the file's own layout"

type options struct {
	paks                      []string
	recursive, inPlace, dry   bool
	ref, list, outDir, dxcDir string
	saveRefs                  string
}

// job is one material to convert and where its result goes.
type job struct{ src, dst string }

func main() {
	exe, _ := os.Executable()

	var o options

	flag.Func("paks", "game folder or .pak file to take v4 references from (repeatable)",
		func(v string) error {
			o.paks = append(o.paks, v)
			return nil
		})
	flag.BoolVar(&o.recursive, "r", false, "also search subfolders of -paks folders")
	flag.StringVar(&o.list, "list", "", "path list, for files that are not under a natives folder")
	flag.StringVar(
		&o.saveRefs,
		"save-refs",
		"",
		"folder to copy the v4 references found in PAKs to",
	)
	flag.StringVar(&o.ref, "ref", "", "one v4 original to use for every file")
	flag.StringVar(&o.outDir, "o", "v4", "output folder")
	flag.BoolVar(&o.inPlace, "inplace", false, "replace the inputs, keeping .v5.bak copies")
	flag.BoolVar(&o.dry, "n", false, "only show which reference each file would use")
	flag.StringVar(
		&o.dxcDir,
		"dxc",
		filepath.Dir(exe),
		"folder holding dxcompiler.dll and dxil.dll",
	)

	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: mmtrdown [flags] <file or folder>...")
		flag.PrintDefaults()
	}

	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	if err := run(flag.Args(), o); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// findJobs expands the arguments. Folders are searched recursively; anything
// found under a natives folder keeps that layout in the output.
func findJobs(args []string, o options) ([]job, error) {
	var jobs []job

	outAbs, err := filepath.Abs(o.outDir)
	if err != nil {
		return nil, err
	}

	add := func(src, rel string) {
		dst := filepath.Join(o.outDir, filepath.FromSlash(rel))
		if o.inPlace {
			dst = src
		}

		jobs = append(jobs, job{src, dst})
	}

	for _, a := range args {
		info, err := os.Stat(a)
		if err != nil {
			return nil, err
		}

		if !info.IsDir() {
			add(a, filepath.Base(a))
			continue
		}

		err = filepath.WalkDir(a, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if e.IsDir() {
				// Do not pick up earlier output.
				if abs, _ := filepath.Abs(path); path != a && strings.EqualFold(abs, outAbs) {
					return fs.SkipDir
				}

				return nil
			}

			if !mmtrName.MatchString(path) {
				return nil
			}

			rel := pakPath(path)
			if rel == "" {
				if rel, err = filepath.Rel(a, path); err != nil {
					return err
				}
			}

			add(path, rel)

			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return jobs, nil
}

// openPaks indexes the PAKs for every path any of the jobs might need.
func openPaks(jobs []job, o options, list map[string][]string) ([]*pak, error) {
	files, err := pakFiles(o.paks, o.recursive)
	if err != nil {
		return nil, err
	}

	wanted := map[uint64]bool{}

	for _, j := range jobs {
		exact, near := candidates(j.src, list)
		for _, p := range append(exact, near...) {
			wanted[pathHash(p)] = true
		}
	}

	var paks []*pak

	for _, f := range files {
		p, err := openPak(f, wanted)
		if err != nil {
			fmt.Printf("warning: skipping %s: %v\n", f, err)
			continue
		}

		paks = append(paks, p)
	}

	if len(paks) == 0 {
		return nil, errors.New("none of the pak files could be read")
	}

	return paks, nil
}

// references returns what to try for a file, best first.
func references(src string, paks []*pak, list map[string][]string) []reference {
	exact, near := candidates(src, list)

	out := lookup(paks, exact)
	out = append(out, lookup(paks, near)...)

	out = append(out, reference{source: builtIn})

	// Neighbors usually share a layout; trying one twice cannot help.
	seen := map[profile]bool{}

	return slices.DeleteFunc(out, func(r reference) bool {
		if r.profile == nil {
			return false
		}

		dup := seen[*r.profile]
		seen[*r.profile] = true

		return dup
	})
}

// usable returns the first reference that passes the checks made before any
// shader is touched.
func usable(src []byte, refs []reference) (reference, error) {
	var first error

	for _, r := range refs {
		_, err := plan(src, r.profile)
		if err == nil {
			return r, nil
		}

		if first == nil {
			first = err
		}
	}

	return reference{}, first
}

// saveRefs copies the references that came from PAKs, keeping their game paths.
func saveRefs(dir string, refs []reference) error {
	for _, r := range refs {
		if r.data == nil {
			continue
		}

		dst := filepath.Join(dir, filepath.FromSlash(r.path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}

		if err := os.WriteFile(dst, r.data, 0o644); err != nil {
			return err
		}
	}

	return nil
}

// backup copies a file to <name>.v5.bak. It never overwrites an existing
// backup, which may be the only v5 copy.
func backup(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(path+".v5.bak", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}

	_, err = f.Write(src)

	return errors.Join(err, f.Close())
}

func overwrites(j job) bool {
	in, inErr := os.Stat(j.src)
	out, outErr := os.Stat(j.dst)

	return inErr == nil && outErr == nil && os.SameFile(in, out)
}

func write(j job, data []byte, o options) error {
	switch {
	case o.inPlace:
		if err := backup(j.src); err != nil {
			return err
		}
	case overwrites(j):
		return errors.New("output would overwrite the input; choose another -o folder")
	}

	if err := os.MkdirAll(filepath.Dir(j.dst), 0o755); err != nil {
		return err
	}

	return os.WriteFile(j.dst, data, 0o644)
}

func run(args []string, o options) error {
	jobs, err := findJobs(args, o)
	if err != nil {
		return err
	}

	if len(jobs) == 0 {
		return errors.New("no .mmtr files found")
	}

	var fixed *reference

	if o.ref != "" {
		data, err := os.ReadFile(o.ref)
		if err != nil {
			return err
		}

		p, err := refProfile(data)
		if err != nil {
			return err
		}

		fixed = &reference{profile: &p, source: o.ref}
	}

	var list map[string][]string

	if o.list != "" {
		if list, err = readList(o.list); err != nil {
			return err
		}
	}

	var paks []*pak

	if len(o.paks) > 0 && fixed == nil {
		if paks, err = openPaks(jobs, o, list); err != nil {
			return err
		}

		defer func() {
			for _, p := range paks {
				p.file.Close()
			}
		}()
	}

	var d *dxc

	if !o.dry {
		if d, err = loadDXC(o.dxcDir); err != nil {
			return err
		}
	}

	failed, skipped, seen := 0, 0, map[string]bool{}

	for _, j := range jobs {
		name := filepath.Base(j.src)
		fail := func(err error) {
			failed++

			fmt.Printf("\r%s: FAILED: %v\n", j.src, err)
		}

		src, err := os.ReadFile(j.src)
		if err != nil {
			fail(err)
			continue
		}

		if len(src) > 6 && string(src[:4]) == "SDF\x00" && le.Uint16(src[4:]) == 4 {
			skipped++

			fmt.Printf("%s: already v4, skipped\n", name)

			continue
		}

		key := strings.ToLower(j.dst)
		if seen[key] {
			fail(errors.New("another input has the same output path"))
			continue
		}

		seen[key] = true

		var refs []reference

		switch {
		case fixed != nil:
			refs = []reference{*fixed}
		case paks != nil:
			refs = references(j.src, paks, list)
		default:
			refs = []reference{{source: builtIn}}
		}

		if o.saveRefs != "" {
			if err := saveRefs(o.saveRefs, refs); err != nil {
				fail(err)
				continue
			}
		}

		if o.dry {
			if r, err := usable(src, refs); err != nil {
				fail(err)
			} else {
				fmt.Printf("%s: would use %s -> %s\n", name, r.source, j.dst)
			}

			continue
		}

		var (
			result  []byte
			changed int
			used    string
		)

		var firstErr error

		for _, r := range refs {
			used = r.source

			result, changed, err = convert(d, src, r.profile, func(done, total int) {
				fmt.Printf("\r%s: %d/%d", name, done, total)
			})
			if err == nil {
				break
			}

			if firstErr == nil {
				firstErr = err
			}
		}

		// The best reference's error says more than the last fallback's.
		if err != nil {
			err = firstErr
		}

		if err == nil {
			err = write(j, result, o)
		}

		if err != nil {
			fail(err)
			continue
		}

		fmt.Printf("\r%s: converted, %d shaders rewritten (reference: %s) -> %s\n",
			name, changed, used, j.dst)
	}

	fmt.Printf("%d files: %d failed, %d already v4\n", len(jobs), failed, skipped)

	if failed > 0 {
		return fmt.Errorf("%d of %d files failed", failed, len(jobs))
	}

	return nil
}
