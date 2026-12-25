package vwsgit

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const ignoreFile = ".gitignore"

type lowerEntry struct {
	mode    uint32
	oid     [sha1.Size]byte
	matches bool
}

type lowerTree struct {
	files map[string]lowerEntry
	dirs  map[string][]string
}

func seedCaches(ctx context.Context, w Workspace, index gitIndex, record []Change) (*monitorState, []indexExtension, error) {
	tree, err := readTree(ctx, w)
	if err != nil {
		return nil, nil, err
	}
	state := &monitorState{Base: w.Base, BootID: w.BootID, Token: newToken(), LowerDirs: make(paths), IndexChanges: make(paths)}
	for dir := range tree.dirs {
		if dir != "" {
			state.LowerDirs.add(dir)
		}
	}
	for _, entry := range index.entries {
		lower, exists := tree.files[entry.path]
		data := index.prefix[entry.offset:]
		if exists && entry.flags&0x3000 == 0 && lower.mode == be.Uint32(data[entryModeOffset:]) &&
			bytes.Equal(lower.oid[:], data[entryOIDOffset:entryOIDOffset+sha1.Size]) {
			lower.matches = true
			tree.files[entry.path] = lower
		} else {
			state.IndexChanges.add(entry.path)
		}
	}
	for path, lower := range tree.files {
		if !lower.matches {
			state.IndexChanges.add(path)
		}
	}
	changes := state.invalidations(record)
	state.Structure, state.Observed = changes.structure, changes.paths
	var dirty []int
	for n, entry := range index.entries {
		if changes.paths.covers(entry.path) || be.Uint32(index.prefix[entry.offset+entryModeOffset:]) == gitlinkMode {
			dirty = append(dirty, n)
		}
	}
	untracked, err := buildUntracked(ctx, w, tree, changes.paths)
	if err != nil {
		return nil, nil, err
	}
	return state, []indexExtension{monitorExtension(state.Token, dirty), {"UNTR", untracked}}, nil
}

func gitInput(ctx context.Context, w Workspace, args ...string) ([]byte, error) {
	return w.Git(ctx, append([]string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args...)...)
}

func readTree(ctx context.Context, w Workspace) (lowerTree, error) {
	tree := lowerTree{files: make(map[string]lowerEntry), dirs: map[string][]string{"": nil}}
	out, err := gitInput(ctx, w, "ls-tree", "-r", "-t", "-z", "--full-tree", w.Base)
	if err != nil {
		return tree, fmt.Errorf("list mounted Git tree %s: %w", w.Base, err)
	}
	rows, err := nulFields(out)
	if err != nil {
		return tree, err
	}
	for _, row := range rows {
		header, path, ok := strings.Cut(row, "\t")
		fields := strings.Split(header, " ")
		if !ok || len(fields) != 3 || !hexString(fields[2], 40) || !relativePath(path) || internalPath(path) {
			return tree, fmt.Errorf("invalid mounted Git tree entry %q", row)
		}
		mode, err := strconv.ParseUint(fields[0], 8, 32)
		if err != nil {
			return tree, fmt.Errorf("invalid mode of Git tree path %q: %w", path, err)
		}
		parent, name := splitPath(path)
		if _, exists := tree.dirs[parent]; !exists {
			return tree, fmt.Errorf("Git tree path %q has no listed parent", path)
		}
		switch {
		case mode == 0o040000 && fields[1] == "tree":
			tree.dirs[parent] = append(tree.dirs[parent], name)
			tree.dirs[path] = nil
		case mode == gitlinkMode && fields[1] == "commit", validMode(uint32(mode)) && mode != gitlinkMode && fields[1] == "blob":
			entry := lowerEntry{mode: uint32(mode)}
			_, _ = hex.Decode(entry.oid[:], []byte(fields[2]))
			tree.files[path] = entry
		default:
			return tree, fmt.Errorf("unsupported mounted Git tree entry %q", row)
		}
	}
	for _, children := range tree.dirs {
		slices.Sort(children)
	}
	return tree, nil
}

func nulFields(out []byte) ([]string, error) {
	if len(out) == 0 {
		return nil, nil
	}
	if out[len(out)-1] != 0 {
		return nil, fmt.Errorf("Git returned a non-terminated NUL field")
	}
	return strings.Split(string(out[:len(out)-1]), "\x00"), nil
}

func splitPath(path string) (parent, name string) {
	slash := strings.LastIndexByte(path, '/')
	if slash < 0 {
		return "", path
	}
	return path[:slash], path[slash+1:]
}

func untrackedIdentity(dir string) string {
	system := strings.ToUpper(runtime.GOOS[:1]) + runtime.GOOS[1:]
	return "Location " + dir + ", system " + system + "\x00"
}

func matchesUntrackedIdentity(dir string, data []byte) bool {
	ident := untrackedIdentity(dir)
	prefix := append(appendGitVarint(nil, len(ident)), ident...)
	const headerTail = 76 + 2*sha1.Size + len(ignoreFile) + 1
	return len(data) > len(prefix)+headerTail && bytes.HasPrefix(data, prefix) &&
		data[len(prefix)+headerTail] != 0
}

func buildUntracked(ctx context.Context, w Workspace, tree lowerTree, changes paths) ([]byte, error) {
	invalidDirs := make(paths)
	for path := range changes {
		if strings.HasSuffix(path, "/") {
			invalidateAncestors(invalidDirs, strings.TrimSuffix(path, "/"))
		} else {
			parent, _ := splitPath(path)
			invalidateAncestors(invalidDirs, parent)
		}
	}
	var candidates []string
	for path, entry := range tree.files {
		_, name := splitPath(path)
		if name == ignoreFile && (entry.mode == 0o100644 || entry.mode == 0o100755) && !changes.covers(path) {
			candidates = append(candidates, path)
		}
	}
	slices.Sort(candidates)
	config, err := readConfig(ctx, w)
	if err != nil {
		return nil, err
	}
	ignores, err := directoryIgnoreHashes(ctx, w, tree, candidates, config)
	if err != nil {
		return nil, err
	}
	for _, path := range candidates {
		if _, ok := ignores[path]; !ok {
			folder, _ := splitPath(path)
			invalidateAncestors(invalidDirs, folder)
		}
	}
	info, global, err := globalIgnoreHashes(ctx, w, config)
	if err != nil {
		return nil, err
	}
	ident := untrackedIdentity(w.Dir)
	body := append(appendGitVarint(nil, len(ident)), ident...)
	body = append(body, make([]byte, 72)...)
	flags := uint32(6)
	if config["status.showuntrackedfiles"] == "all" {
		flags = 0
	}
	body = be.AppendUint32(body, flags)
	body = append(body, info[:]...)
	body = append(body, global[:]...)
	body = append(append(body, ignoreFile...), 0)
	body = appendGitVarint(body, len(tree.dirs))
	var validBits, ignoreBits []int
	var ignoreHashes []byte
	row := 0
	var visit func(string, string, bool)
	visit = func(folder, name string, replaced bool) {
		children := tree.dirs[folder]
		p := folder
		if p != "" {
			p += "/"
		}
		replaced = replaced || changes.has(p)
		if !replaced && !invalidDirs.has(folder) {
			validBits = append(validBits, row)
		}
		if hash, ok := ignores[p+ignoreFile]; ok {
			ignoreBits = append(ignoreBits, row)
			ignoreHashes = append(ignoreHashes, hash[:]...)
		}
		row++
		body = append(body, 0)
		body = appendGitVarint(body, len(children))
		body = append(append(body, name...), 0)
		for _, child := range children {
			visit(p+child, child, replaced)
		}
	}
	visit("", "", false)
	body = append(body, encodeBitmap(validBits)...)
	body = append(body, encodeBitmap(nil)...)
	body = append(body, encodeBitmap(ignoreBits)...)
	body = append(body, make([]byte, 36*len(validBits))...)
	body = append(body, ignoreHashes...)
	return append(body, 0), nil
}

func invalidateAncestors(dirs paths, folder string) {
	for !dirs.has(folder) {
		dirs.add(folder)
		if folder == "" {
			return
		}
		folder, _ = splitPath(folder)
	}
}

func appendGitVarint(dst []byte, value int) []byte {
	var digits [10]byte
	i := len(digits) - 1
	digits[i] = byte(value & 127)
	for value >>= 7; value > 0; value >>= 7 {
		value--
		i--
		digits[i] = byte(value&127) | 128
	}
	return append(dst, digits[i:]...)
}

func readConfig(ctx context.Context, w Workspace) (map[string]string, error) {
	out, err := gitInput(ctx, w, "config", "--null", "--list")
	if err != nil {
		return nil, err
	}
	fields, err := nulFields(out)
	if err != nil {
		return nil, err
	}
	config := make(map[string]string)
	for _, field := range fields {
		name, value, explicit := strings.Cut(field, "\n")
		if !explicit {
			value = "true"
		}
		config[name] = value
	}
	return config, nil
}

func directoryIgnoreHashes(ctx context.Context, w Workspace, tree lowerTree, candidates []string, config map[string]string) (map[string][sha1.Size]byte, error) {
	result := make(map[string][sha1.Size]byte)
	for len(candidates) != 0 {
		count, size := 0, 0
		for count < len(candidates) && size < 24*1024 {
			size += len(candidates[count]) + 1
			count++
		}
		batch := candidates[:count]
		candidates = candidates[count:]
		attributes, err := ignoreAttributes(ctx, w, batch)
		if err != nil {
			return nil, err
		}
		for _, path := range batch {
			entry := tree.files[path]
			convert, known := cleanConversion(attributes[path], config["core.autocrlf"])
			if !known {
				continue
			}
			if entry.matches && !convert {
				result[path] = entry.oid
				continue
			}
			content, err := gitInput(ctx, w, "cat-file", "blob", hex.EncodeToString(entry.oid[:]))
			if err != nil {
				continue
			}
			result[path] = ignoreHash(content)
		}
	}
	return result, nil
}

func ignoreAttributes(ctx context.Context, w Workspace, paths []string) (map[string]map[string]string, error) {
	out, err := gitInput(ctx, w, append([]string{"check-attr", "-z", "--all", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	fields, err := nulFields(out)
	if err != nil || len(fields)%3 != 0 {
		return nil, fmt.Errorf("invalid Git check-attr output")
	}
	attrs := make(map[string]map[string]string)
	for i := 0; i < len(fields); i += 3 {
		p := fields[i]
		if attrs[p] == nil {
			attrs[p] = make(map[string]string)
		}
		attrs[p][fields[i+1]] = fields[i+2]
	}
	return attrs, nil
}

func cleanConversion(attrs map[string]string, autoCRLF string) (converts, known bool) {
	if _, ok := attrs["filter"]; ok {
		return false, false
	}
	if _, ok := attrs["working-tree-encoding"]; ok {
		return false, false
	}
	if attrs["ident"] == "set" {
		return true, true
	}
	text := attrs["text"]
	if text == "" {
		text = attrs["crlf"]
	}
	if text == "unset" {
		return false, true
	}
	if eol := attrs["eol"]; eol == "lf" || eol == "crlf" {
		return true, true
	} else if eol != "" && eol != "unset" {
		return false, false
	}
	switch text {
	case "set", "auto", "input":
		return true, true
	case "":
		switch strings.ToLower(autoCRLF) {
		case "true", "yes", "on", "input", "1":
			return true, true
		case "", "false", "no", "off", "0":
			return false, true
		}
	}
	return false, false
}

func globalIgnoreHashes(ctx context.Context, w Workspace, config map[string]string) ([sha1.Size]byte, [sha1.Size]byte, error) {
	var zero [sha1.Size]byte
	out, err := gitInput(ctx, w, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return zero, zero, err
	}
	info := ignoreHashFile(strings.TrimSuffix(string(out), "\n"))
	if _, explicit := config["core.excludesfile"]; explicit {
		out, err := gitInput(ctx, w, "config", "--null", "--type=path", "--get", "core.excludesfile")
		if err != nil {
			return zero, zero, err
		}
		fields, err := nulFields(out)
		if err != nil || len(fields) != 1 {
			return zero, zero, fmt.Errorf("invalid Git core.excludesFile path")
		}
		name := fields[0]
		if name != "" && !filepath.IsAbs(name) {
			name = filepath.Join(w.Dir, name)
		}
		return info, ignoreHashFile(name), nil
	}
	out, err = gitInput(ctx, w, "var", "GIT_CONFIG_GLOBAL")
	if err == nil {
		locations := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(locations) == 2 && filepath.Base(locations[0]) == "config" && filepath.Base(filepath.Dir(locations[0])) == "git" {
			return info, ignoreHashFile(filepath.Join(filepath.Dir(locations[0]), "ignore")), nil
		}
	}
	return info, zero, nil
}

func ignoreHashFile(path string) [sha1.Size]byte {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() >= 100*1024*1024 {
		return [sha1.Size]byte{}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return [sha1.Size]byte{}
	}
	return ignoreHash(content)
}

func ignoreHash(content []byte) [sha1.Size]byte {
	size := len(content)
	if size > 0 {
		size++
	}
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", size)
	_, _ = h.Write(content)
	if size > 0 {
		_, _ = h.Write([]byte{'\n'})
	}
	var result [sha1.Size]byte
	h.Sum(result[:0])
	return result
}
