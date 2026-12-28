package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/routefile"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const anyMethod = "ANY"

var methodShape = regexp.MustCompile(`^[A-Z]+$`)

// routeFlag is the --route flag: each route as it is set, refused there when it is malformed, so the
// run never builds a server for a mistyped route.
type routeFlag []string

func (r *routeFlag) String() string { return strings.Join(*r, ", ") }

func (r *routeFlag) Set(text string) error {
	if _, _, err := parseRoute(text); err != nil {
		return err
	}
	*r = append(*r, text)
	return nil
}

func parseRoute(text string) (method, pattern string, err error) {
	method, pattern, ok := strings.Cut(strings.TrimSpace(text), " ")
	pattern = strings.TrimSpace(pattern)
	if !ok || !methodShape.MatchString(method) || !strings.HasPrefix(pattern, "/") {
		return "", "", fmt.Errorf("the route %q is not <METHOD> <pattern>, with an upper-case method or ANY and a pattern that starts with /", text)
	}
	return method, pattern, nil
}

// selectRoutes is the input of the run: each mount a route names by its method (ANY for every one)
// and its pattern, where * stands for any run of characters, and each mount of the module; every
// mount where neither is given. A route that names no mount is refused, as a mistyped one.
func selectRoutes(mounts []sidebyside.Mount, routes []string, module map[string]bool) ([]sidebyside.Mount, error) {
	if len(routes) == 0 && module == nil {
		return mounts, nil
	}
	type route struct {
		text, method string
		pattern      *regexp.Regexp
		named        bool
	}
	var given []*route
	for _, text := range routes {
		method, pattern, err := parseRoute(text)
		if err != nil {
			return nil, err
		}
		quoted := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*")
		given = append(given, &route{text: text, method: method, pattern: regexp.MustCompile("^" + quoted + "$")})
	}
	var selected []sidebyside.Mount
	for _, mount := range mounts {
		chosen := module[mount.Name()]
		for _, r := range given {
			if (r.method == anyMethod || r.method == mount.Method) && r.pattern.MatchString(mount.Pattern) {
				r.named, chosen = true, true
			}
		}
		if chosen {
			selected = append(selected, mount)
		}
	}
	for _, r := range given {
		if !r.named {
			return nil, fmt.Errorf("the route %q names no mount of the base's route table", r.text)
		}
	}
	if module != nil && len(module) == 0 {
		return nil, errors.New("the module holds no route of the base's route table")
	}
	return selected, nil
}

// moduleRoutes names the mounts of a module: each mount whose route file (routefile.Name) lies under
// one of the paths of the module's note, .dispatch/architecture/<note>.md, in any of the roots, the
// base's and the head's checkouts, since a pull request that moves a module's routes moves their
// files.
func moduleRoutes(roots []string, note string, mounts []sidebyside.Mount) (map[string]bool, error) {
	files := map[string]bool{}
	found := false
	for _, root := range roots {
		paths, err := notePaths(filepath.Join(root, ".dispatch", "architecture", note+".md"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the module %s: %w", note, err)
		}
		found = true
		for _, path := range paths {
			err := filepath.WalkDir(filepath.Join(root, path), func(_ string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !entry.IsDir() && routefile.Is(entry.Name()) {
					files[entry.Name()] = true
				}
				return nil
			})
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("walk the module %s's path %s: %w", note, path, err)
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("no checkout holds the module %s's note, .dispatch/architecture/%s.md", note, note)
	}
	named := map[string]bool{}
	for _, mount := range mounts {
		name, err := routefile.Name(mount.Method, mount.Pattern)
		if err == nil && files[name] {
			named[mount.Name()] = true
		}
	}
	return named, nil
}

// notePaths reads the paths list of a note's front matter.
func notePaths(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var paths []string
	lines := bufio.NewScanner(file)
	inFront, inPaths := false, false
	for lines.Scan() {
		line := lines.Text()
		switch {
		case line == "---" && !inFront:
			inFront = true
		case line == "---":
			return paths, nil
		case !inFront:
		case strings.HasPrefix(line, "paths:"):
			inPaths = true
		case inPaths && strings.HasPrefix(strings.TrimSpace(line), "- "):
			paths = append(paths, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")))
		default:
			inPaths = false
		}
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s holds no front matter", path)
}
