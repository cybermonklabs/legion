package vwsgit

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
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
	files    map[string]lowerEntry
	dirs     map[string][]string
	metadata []string
}

func seedCaches(ctx context.Context, w Workspace, tree lowerTree, index gitIndex, record []Change, config map[string]string, mode UntrackedMode) (*monitorState, []indexExtension, error) {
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
	extensions := []indexExtension{monitorExtension(state.Token, dirty)}
	if mode == UntrackedNone {
		return state, extensions, nil
	}
	if config == nil {
		var err error
		config, err = readConfig(ctx, w)
		if err != nil {
			return nil, nil, err
		}
	}
	untracked, err := buildUntracked(ctx, w, tree, changes.paths, config, mode)
	if err != nil {
		return nil, nil, err
	}
	return state, append(extensions, indexExtension{"UNTR", untracked}), nil
}

func gitInput(ctx context.Context, w Workspace, args ...string) ([]byte, error) {
	return gitWithInput(ctx, w, "", args...)
}

func gitWithInput(ctx context.Context, w Workspace, stdin string, args ...string) ([]byte, error) {
	return w.Git(ctx, stdin, append([]string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args...)...)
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
			if (mode == 0o100644 || mode == 0o100755) && (name == ignoreFile || name == ".gitattributes") {
				tree.metadata = append(tree.metadata, path)
			}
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

func untrackedFlags(mode UntrackedMode) uint32 {
	if mode == UntrackedAll {
		return 0
	}
	return 6 // DIR_SHOW_OTHER_DIRECTORIES | DIR_HIDE_EMPTY_DIRECTORIES
}

func matchesUntrackedCache(dir string, data []byte, mode UntrackedMode) bool {
	ident := untrackedIdentity(dir)
	prefix := append(appendGitVarint(nil, len(ident)), ident...)
	const flagsOffset = 72 // two serialized stat_data records
	const headerTail = flagsOffset + 4 + 2*sha1.Size + len(ignoreFile) + 1
	return len(data) > len(prefix)+headerTail && bytes.HasPrefix(data, prefix) &&
		be.Uint32(data[len(prefix)+flagsOffset:]) == untrackedFlags(mode) &&
		data[len(prefix)+headerTail] != 0
}

func buildUntracked(ctx context.Context, w Workspace, tree lowerTree, changes paths, config map[string]string, mode UntrackedMode) ([]byte, error) {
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
	ignores, err := directoryIgnoreHashes(ctx, w, tree, candidates, changes, config)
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
	body = be.AppendUint32(body, untrackedFlags(mode))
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

func directoryIgnoreHashes(ctx context.Context, w Workspace, tree lowerTree, candidates []string, changes paths, config map[string]string) (map[string][sha1.Size]byte, error) {
	result := make(map[string][sha1.Size]byte)
	if len(candidates) == 0 {
		return result, nil
	}
	if _, explicit := config["core.attributesfile"]; explicit {
		name, err := configGitPath(ctx, w, "core.attributesfile")
		if err != nil {
			return nil, err
		}
		if inWorktree(w.Dir, name) {
			return result, nil
		}
	}
	metadata := make(paths)
	var backed []string
	for _, path := range candidates {
		if !collectAttributeBlobs(tree, changes, path, metadata) {
			continue
		}
		backed = append(backed, path)
		entry := tree.files[path]
		metadata.add(hex.EncodeToString(entry.oid[:]))
	}
	if len(backed) == 0 {
		return result, nil
	}
	if err := fetchMetadataBlobs(ctx, w, slices.Sorted(maps.Keys(metadata))); err != nil {
		return nil, err
	}
	attributes, err := ignoreAttributes(ctx, w, backed)
	if err != nil {
		return nil, err
	}
	pending := make(map[string]string)
	blobs := make(paths)
	for _, path := range backed {
		entry := tree.files[path]
		convert, known := cleanConversion(attributes[path], config["core.autocrlf"])
		if !known {
			continue
		}
		if entry.matches && !convert {
			result[path] = entry.oid
			continue
		}
		oid := hex.EncodeToString(entry.oid[:])
		pending[path] = oid
		blobs.add(oid)
	}
	hashes, err := readIgnoreBlobs(ctx, w, slices.Sorted(maps.Keys(blobs)))
	if err != nil {
		return nil, err
	}
	for path, oid := range pending {
		if hash, ok := hashes[oid]; ok {
			result[path] = hash
		}
	}
	return result, nil
}

func collectAttributeBlobs(tree lowerTree, changes paths, path string, metadata paths) bool {
	folder, _ := splitPath(path)
	for {
		name := ".gitattributes"
		if folder != "" {
			name = folder + "/" + name
		}
		if changes.covers(name) {
			return false
		}
		if entry, ok := tree.files[name]; ok && (entry.mode == 0o100644 || entry.mode == 0o100755) {
			metadata.add(hex.EncodeToString(entry.oid[:]))
		}
		if folder == "" {
			return true
		}
		folder, _ = splitPath(folder)
	}
}

func fetchMetadataBlobs(ctx context.Context, w Workspace, ids []string) error {
	out, err := gitWithInput(ctx, w, strings.Join(ids, "\n")+"\n", "--no-lazy-fetch", "cat-file", "--batch-check")
	if err != nil {
		return err
	}
	rows := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(rows) != len(ids) {
		return fmt.Errorf("Git returned %d metadata object rows, want %d", len(rows), len(ids))
	}
	var missing []string
	for i, row := range rows {
		fields := strings.Fields(row)
		switch {
		case len(fields) == 2 && fields[0] == ids[i] && fields[1] == "missing":
			missing = append(missing, ids[i])
		case len(fields) == 3 && fields[0] == ids[i] && fields[1] == "blob":
		default:
			return fmt.Errorf("invalid Git metadata object row %q", row)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	_, err = gitWithInput(ctx, w, strings.Join(missing, "\n")+"\n", "-c", "fetch.negotiationAlgorithm=noop",
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-gc",
		"--recurse-submodules=no", "--filter=blob:none", "--stdin", "--", "origin")
	return err
}

func readIgnoreBlobs(ctx context.Context, w Workspace, ids []string) (map[string][sha1.Size]byte, error) {
	result := make(map[string][sha1.Size]byte, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	out, err := gitWithInput(ctx, w, strings.Join(ids, "\n")+"\n", "--no-lazy-fetch", "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		line, body, ok := bytes.Cut(out, []byte{'\n'})
		fields := bytes.Fields(line)
		if !ok || len(fields) != 3 || string(fields[0]) != id || string(fields[1]) != "blob" {
			return nil, fmt.Errorf("invalid Git ignore blob header for %s", id)
		}
		size, err := strconv.Atoi(string(fields[2]))
		if err != nil || size < 0 || size >= len(body) || body[size] != '\n' {
			return nil, fmt.Errorf("invalid Git ignore blob size for %s", id)
		}
		if size < 100*1024*1024 {
			result[id] = ignoreHash(body[:size])
		}
		out = body[size+1:]
	}
	if len(out) != 0 {
		return nil, fmt.Errorf("unexpected trailing data after Git ignore blobs")
	}
	return result, nil
}

func ignoreAttributes(ctx context.Context, w Workspace, paths []string) (map[string]map[string]string, error) {
	out, err := gitWithInput(ctx, w, strings.Join(paths, "\x00")+"\x00",
		"--no-lazy-fetch", "check-attr", "--cached", "-z", "--all", "--stdin")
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

func configGitPath(ctx context.Context, w Workspace, key string) (string, error) {
	out, err := gitInput(ctx, w, "config", "--null", "--type=path", "--get", key)
	if err != nil {
		return "", err
	}
	fields, err := nulFields(out)
	if err != nil || len(fields) != 1 {
		return "", fmt.Errorf("invalid Git %s path", key)
	}
	name := fields[0]
	if name != "" && !filepath.IsAbs(name) {
		name = filepath.Join(w.Dir, name)
	}
	return name, nil
}

func inWorktree(dir, path string) bool {
	if path == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func globalIgnoreHashes(ctx context.Context, w Workspace, config map[string]string) ([sha1.Size]byte, [sha1.Size]byte, error) {
	var zero [sha1.Size]byte
	out, err := gitInput(ctx, w, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return zero, zero, err
	}
	info := ignoreHashFile(strings.TrimSuffix(string(out), "\n"))
	if _, explicit := config["core.excludesfile"]; explicit {
		name, err := configGitPath(ctx, w, "core.excludesfile")
		if err != nil {
			return zero, zero, err
		}
		if inWorktree(w.Dir, name) {
			return info, zero, nil
		}
		return info, ignoreHashFile(name), nil
	}
	out, err = gitInput(ctx, w, "var", "GIT_CONFIG_GLOBAL")
	if err == nil {
		locations := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(locations) == 2 && filepath.Base(locations[0]) == "config" && filepath.Base(filepath.Dir(locations[0])) == "git" {
			name := filepath.Join(filepath.Dir(locations[0]), "ignore")
			if !inWorktree(w.Dir, name) {
				return info, ignoreHashFile(name), nil
			}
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
