package join

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

type source struct {
	repo, commit string
	tree         []string
	cache        map[string][]byte
}

func openSource(repo, revision string) (*source, error) {
	commit, err := gitOut(repo, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return nil, err
	}
	s := &source{repo: repo, commit: strings.TrimSpace(commit), cache: map[string][]byte{}}
	list, err := gitOut(repo, "ls-tree", "-r", "--name-only", "-z", s.commit)
	if err != nil {
		return nil, err
	}
	for _, f := range strings.Split(list, "\x00") {
		if f != "" {
			s.tree = append(s.tree, f)
		}
	}
	slices.Sort(s.tree)
	return s, nil
}

func gitOut(repo string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func (s *source) read(files ...string) (map[string][]byte, error) {
	out := map[string][]byte{}
	var want []string
	for _, f := range files {
		if b, ok := s.cache[f]; ok {
			out[f] = b
		} else if !slices.Contains(want, f) {
			want = append(want, f)
		}
	}
	if len(want) == 0 {
		return out, nil
	}
	cmd := exec.Command("git", "-C", s.repo, "cat-file", "--batch")
	var in bytes.Buffer
	for _, f := range want {
		fmt.Fprintf(&in, "%s:%s\n", s.commit, f)
	}
	cmd.Stdin = &in
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := bufio.NewReader(stdout)
	for _, f := range want {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file: %q", header)
		}
		n, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, err
		}
		body := make([]byte, n+1)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, err
		}
		s.cache[f] = body[:n]
		out[f] = body[:n]
	}
	return out, cmd.Wait()
}

func (s *source) firstFile(dir string) string {
	var any string
	for _, f := range s.tree {
		if path.Dir(f) != dir {
			continue
		}
		if any == "" {
			any = f
		}
		if strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
			return f
		}
	}
	return any
}

func (s *source) modules() (map[string]string, error) {
	var mods, pkgs []string
	for _, f := range s.tree {
		if strings.Contains(f, "testdata/") || strings.Contains(f, "node_modules/") {
			continue
		}
		switch path.Base(f) {
		case "go.mod":
			mods = append(mods, f)
		case "package.json":
			pkgs = append(pkgs, f)
		}
	}
	files, err := s.read(append(append(mods, pkgs...), "go.work")...)
	if err != nil {
		return nil, err
	}
	declared := map[string][]string{}
	for _, f := range mods {
		data, ok := files[f]
		if !ok {
			continue
		}
		if p := modfile.ModulePath(data); p != "" {
			declared[p] = append(declared[p], path.Dir(f))
		}
	}
	var used []string
	if data, ok := files["go.work"]; ok {
		w, err := modfile.ParseWork("go.work", data, nil)
		if err != nil {
			return nil, err
		}
		for _, u := range w.Use {
			used = append(used, path.Clean(u.Path))
		}
	}
	out, err := pickModuleFolders(declared, used)
	if err != nil {
		return nil, err
	}
	scoped, err := npmScopedNames(files, pkgs)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, scoped)
	return out, nil
}

func npmScopedNames(files map[string][]byte, pkgs []string) (map[string]string, error) {
	dirs := map[string][]string{}
	for _, f := range pkgs {
		data, ok := files[f]
		if !ok {
			continue
		}
		var p struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if scope, rest, ok := strings.Cut(p.Name, "/"); ok && strings.HasPrefix(scope, "@") && len(scope) > 1 && rest != "" {
			dirs[p.Name] = append(dirs[p.Name], path.Dir(f))
		}
	}
	out := map[string]string{}
	for name, ds := range dirs {
		if len(ds) != 1 {
			slices.Sort(ds)
			return nil, fmt.Errorf("the npm package %s is declared in %s, so no one folder is the package", name, strings.Join(ds, ", "))
		}
		out[name] = ds[0]
	}
	return out, nil
}

func pickModuleFolders(declared map[string][]string, used []string) (map[string]string, error) {
	out := map[string]string{}
	for p, dirs := range declared {
		if len(dirs) == 1 {
			out[p] = dirs[0]
			continue
		}
		var inWork []string
		for _, d := range dirs {
			if slices.Contains(used, d) {
				inWork = append(inWork, d)
			}
		}
		if len(inWork) != 1 {
			slices.Sort(dirs)
			return nil, fmt.Errorf("the module path %s is declared in %s, and go.work uses %d of them, so no one folder is the module", p, strings.Join(dirs, ", "), len(inWork))
		}
		out[p] = inWork[0]
	}
	return out, nil
}

type scrubber struct {
	re     *regexp.Regexp
	inPath *regexp.Regexp
	dirs   map[string]string
}

func newScrubber(modules map[string]string) *scrubber {
	var keys, scoped []string
	for k := range modules {
		if host, _, _ := strings.Cut(k, "/"); strings.Contains(host, ".") || strings.HasPrefix(k, "@") {
			keys = append(keys, k)
		}
		if strings.HasPrefix(k, "@") {
			scoped = append(scoped, k)
		}
	}
	if len(keys) == 0 {
		return &scrubber{}
	}
	s := &scrubber{re: regexp.MustCompile(`(^|[^A-Za-z0-9_.~/-])(` + alternation(keys) + `)([^A-Za-z0-9_~-]|$)`), dirs: modules}
	if len(scoped) > 0 {
		s.inPath = regexp.MustCompile(`(/)(` + alternation(scoped) + `)([^A-Za-z0-9_~-]|$)`)
	}
	return s
}

func alternation(names []string) string {
	names = slices.Clone(names)
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	quoted := make([]string, len(names))
	for i, k := range names {
		quoted[i] = regexp.QuoteMeta(k)
	}
	return strings.Join(quoted, "|")
}

func (s *scrubber) text(t string) string {
	if s.re == nil || t == "" {
		return t
	}
	t = s.re.ReplaceAllStringFunc(t, func(m string) string {
		sub := s.re.FindStringSubmatch(m)
		return sub[1] + s.dirs[sub[2]] + sub[3]
	})
	if s.inPath == nil {
		return t
	}
	return s.inPath.ReplaceAllStringFunc(t, func(m string) string {
		sub := s.inPath.FindStringSubmatch(m)
		return sub[1] + "<the npm package in " + s.dirs[sub[2]] + ">" + sub[3]
	})
}
