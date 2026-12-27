package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	mmtrName  = regexp.MustCompile(`(?i)\.mmtr\.\d+$`)
	numbered  = regexp.MustCompile(`(?i)^(.*_)(\d+)(\.mmtr\.\d+)$`)
	patchName = regexp.MustCompile(`(?i)patch_(\d+)`)
)

// maxSibling is how many numbered neighbors of a material are tried.
const maxSibling = 32

// pakPath returns the part of a file path from its "natives" folder on, which
// is the name the game's PAKs use, or "" if there is no such folder.
func pakPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}

	parts := strings.Split(filepath.ToSlash(abs), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.EqualFold(parts[i], "natives") {
			return strings.Join(parts[i:], "/")
		}
	}

	return ""
}

// readList maps lower case file names to the mmtr paths in a path list.
func readList(path string) (map[string][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := map[string][]string{}
	s := bufio.NewScanner(f)

	for s.Scan() {
		line := strings.ToLower(strings.TrimSpace(s.Text()))
		if !mmtrName.MatchString(line) {
			continue
		}

		name := line[strings.LastIndexByte(line, '/')+1:]
		if !slices.Contains(out[name], line) {
			out[name] = append(out[name], line)
		}
	}

	return out, s.Err()
}

// candidates lists the game paths that could serve as a reference for a file.
// exact holds the file's own path, then every listed path with the same file
// name. near holds numbered neighbors, nearest first: custom materials such as
// mas990010_4 are only found through one.
func candidates(file string, list map[string][]string) (exact, near []string) {
	self := pakPath(file)
	if self != "" {
		exact = []string{self}
	}

	for _, p := range list[strings.ToLower(filepath.Base(file))] {
		if !strings.EqualFold(p, self) {
			exact = append(exact, p)
		}
	}

	m := numbered.FindStringSubmatch(filepath.Base(file))
	if m == nil {
		return exact, nil
	}

	own, _ := strconv.Atoi(m[2])

	var order []int

	for i := range maxSibling {
		if i != own {
			order = append(order, i)
		}
	}

	distance := func(i int) int { return max(i-own, own-i) }

	slices.SortStableFunc(
		order,
		func(a, b int) int { return cmp.Compare(distance(a), distance(b)) },
	)

	for _, i := range order {
		name := m[1] + strconv.Itoa(i) + m[3]

		if self != "" {
			near = append(near, self[:strings.LastIndexByte(self, '/')+1]+name)
		}

		near = append(near, list[strings.ToLower(name)]...)
	}

	return exact, near
}

// pakFiles expands files and folders into PAKs, highest priority first: later
// patches override earlier ones.
func pakFiles(args []string, recursive bool) ([]string, error) {
	var out []string

	for _, a := range args {
		info, err := os.Stat(a)
		if err != nil {
			return nil, err
		}

		if !info.IsDir() {
			out = append(out, a)
			continue
		}

		before := len(out)

		err = filepath.WalkDir(a, func(path string, e fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case e.IsDir() && path != a && !recursive:
				return fs.SkipDir
			case !e.IsDir() && strings.EqualFold(filepath.Ext(path), ".pak"):
				out = append(out, path)
			}

			return nil
		})
		if err != nil {
			return nil, err
		}

		if len(out) == before {
			return nil, fmt.Errorf("no .pak files in %s (use -r to search subfolders)", a)
		}
	}

	patch := func(p string) int {
		if m := patchName.FindStringSubmatch(filepath.Base(p)); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}

		return 0
	}

	slices.SortStableFunc(out, func(a, b string) int {
		return cmp.Or(
			cmp.Compare(patch(b), patch(a)),
			strings.Compare(strings.ToLower(filepath.Base(b)), strings.ToLower(filepath.Base(a))),
		)
	})

	return out, nil
}

type reference struct {
	profile *profile
	source  string
	path    string // game path of the v4 copy, if it came from a PAK
	data    []byte
}

// lookup returns the v4 copies of the given game paths. Copies that are not v4,
// such as ones a mod has patched in, are passed over.
func lookup(paks []*pak, paths []string) (out []reference) {
	for _, path := range paths {
		hash := pathHash(path)

		for _, p := range paks {
			e, ok := p.entries[hash]
			if !ok {
				continue
			}

			data, err := p.read(e)
			if err == nil {
				var prof profile
				if prof, err = refProfile(data); err == nil {
					source := path + " in " + filepath.Base(p.path)
					out = append(out, reference{&prof, source, path, data})

					break
				}
			}

			if !errors.Is(err, errNotV4) {
				fmt.Printf("warning: %s in %s: %v\n", path, filepath.Base(p.path), err)
			}
		}
	}

	return out
}
