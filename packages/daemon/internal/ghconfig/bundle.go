package ghconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

type Bundle struct {
	Default            string
	Dirs               map[string]Rendered
	Pairs              []ghrepo.Rename
	InstallationOwners []string
}

var ownerLogin = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,38}$`)

func IsOwner(owner string) bool { return ownerLogin.MatchString(owner) }

func Dir(root, name string) string { return filepath.Join(root, name) }

func RepositoryName(repo string) string {
	return strings.TrimSuffix(strings.ToLower(repo), ".git")
}

const PairsFile = "renames.txt"

func RenderPairs(pairs []ghrepo.Rename) string {
	var text strings.Builder
	for _, pair := range pairs {
		text.WriteString(pair.From.String())
		text.WriteString(" ")
		text.WriteString(pair.To.String())
		text.WriteString("\n")
	}
	return text.String()
}

func ParsePairs(data []byte) ([]ghrepo.Rename, error) {
	var pairs []ghrepo.Rename
	for at, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		from, to, two := strings.Cut(line, " ")
		if !two {
			return nil, fmt.Errorf("line %d of the gh bundle's %s is no `<from> <to>` rename pair: %q", at+1, PairsFile, line)
		}
		moved, err := ghrepo.Parse("the repository a rename moved", from)
		if err != nil {
			return nil, fmt.Errorf("line %d of the gh bundle's %s: %w", at+1, PairsFile, err)
		}
		serving, err := ghrepo.Parse("the repository a rename moved it to", to)
		if err != nil {
			return nil, fmt.Errorf("line %d of the gh bundle's %s: %w", at+1, PairsFile, err)
		}
		pairs = append(pairs, ghrepo.Rename{From: moved, To: serving})
	}
	return pairs, nil
}

func ReadPairs(root string) ([]ghrepo.Rename, error) {
	data, err := readRegularFollowing(filepath.Join(root, PairsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParsePairs(data)
}

const PrepushRepositoriesFile = "prepush-repositories.txt"

func RenderPrepushRepositories(urls []string) string {
	var text strings.Builder
	for _, url := range urls {
		text.WriteString(url)
		text.WriteString("\n")
	}
	return text.String()
}

func ReadPrepushRepositories(path string) ([]string, error) {
	data, err := readRegularFollowing(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, line := range strings.Split(string(data), "\n") {
		if url := strings.TrimSpace(line); url != "" {
			urls = append(urls, url)
		}
	}
	return urls, nil
}

func RouteDir(pairs []ghrepo.Rename, owner, name string) (dir string, pair ghrepo.Rename, moved bool) {
	repository := owner + "/" + name
	for _, pair := range pairs {
		if strings.EqualFold(pair.From.String(), repository) {
			return strings.ToLower(pair.To.Owner()), pair, true
		}
	}
	return strings.ToLower(owner), ghrepo.Rename{}, false
}

func (b Bundle) RoutedByOwner(recorded ghrepo.Repository) Bundle {
	routed := b
	routed.Dirs = maps.Clone(b.Dirs)
	for _, pair := range b.Pairs {
		from := strings.ToLower(pair.From.Owner())
		if lease, held := b.Dirs[strings.ToLower(pair.To.Owner())]; held {
			routed.Dirs[from] = lease
		} else {
			delete(routed.Dirs, from)
		}
	}
	if !recorded.IsZero() {
		routed.Default = strings.ToLower(recorded.Owner())
	}
	return routed
}

func (b Bundle) DirNames() []string { return slices.Sorted(maps.Keys(b.Dirs)) }

func (b Bundle) Validate() error {
	if b.Default == "" {
		return errors.New("gh bundle names no default owner")
	}
	for _, name := range b.DirNames() {
		if !IsOwner(name) {
			return fmt.Errorf("gh bundle directory %q is no lowercased GitHub login", name)
		}
	}
	if !IsOwner(b.Default) {
		return fmt.Errorf("gh bundle default owner %q is not a lowercased GitHub login", b.Default)
	}
	if _, ok := b.Dirs[b.Default]; !ok {
		return fmt.Errorf("gh bundle default owner %q has no gh files in the bundle", b.Default)
	}
	for _, pair := range b.Pairs {
		if pair.From.IsZero() || pair.To.IsZero() {
			return fmt.Errorf("gh bundle rename pair %q -> %q names no repository on one side", pair.From, pair.To)
		}
	}
	return nil
}

func WriteBundle(root string, bundle Bundle, modes paneuser.Modes) (changed []string, err error) {
	if err := bundle.Validate(); err != nil {
		return nil, err
	}
	if err := modes.MakeDir(root, modes.Dir()); err != nil {
		return nil, err
	}
	for _, name := range bundle.DirNames() {
		dirChanged, err := Write(Dir(root, name), bundle.Dirs[name], modes)
		if err != nil {
			return nil, fmt.Errorf("write %s's gh files: %w", name, err)
		}
		if dirChanged {
			changed = append(changed, name)
		}
	}
	if _, err := replaceFile(filepath.Join(root, PairsFile), RenderPairs(bundle.Pairs), modes); err != nil {
		return nil, fmt.Errorf("write the gh bundle's %s: %w", PairsFile, err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve the gh bundle's root %s: %w", root, err)
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() == PairsFile && !entry.IsDir() {
			continue
		}
		if _, owned := bundle.Dirs[entry.Name()]; !owned || !entry.IsDir() {
			if err := rolefile.RemoveTree(filepath.Join(resolved, entry.Name())); err != nil {
				return nil, fmt.Errorf("remove %s from the gh bundle: %w", entry.Name(), err)
			}
			continue
		}
		ownerDir := Dir(resolved, entry.Name())
		under, err := os.ReadDir(ownerDir)
		if err != nil {
			return nil, err
		}
		for _, sub := range under {
			if !sub.IsDir() {
				continue
			}
			if err := rolefile.RemoveTree(filepath.Join(ownerDir, sub.Name())); err != nil {
				return nil, fmt.Errorf("remove %s/%s from the gh bundle: %w", entry.Name(), sub.Name(), err)
			}
		}
	}
	return changed, nil
}

func EmptyBundle(root string, modes paneuser.Modes) error {
	if err := modes.MakeDir(root, modes.Dir()); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve the gh bundle's root %s: %w", root, err)
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := rolefile.RemoveTree(filepath.Join(resolved, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
