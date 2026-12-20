package conflicts

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A listedPack is one finished pack of the clone, as a maintenance pass lists it under the fetch
// lock: its path without the extension, the FileInfo of its .pack (the pass removes the pack only
// while its .pack is still this file), whether a .promisor marks it, and its object count from its
// .idx, -1 where the .idx is not version 2. A pack of count -1, or with no .promisor, is never
// rolled up.
type listedPack struct {
	base     string
	info     os.FileInfo
	promisor bool
	objects  int64
}

// packExtensions are the files a pack can have, its .idx first: removing a pack starts with the
// file git finds it by, so no git that reads objects/pack again meets an .idx whose .pack is gone.
var packExtensions = []string{".idx", ".pack", ".rev", ".promisor", ".bitmap", ".mtimes"}

// idxMagic opens a version-2 pack index.
var idxMagic = []byte{0xff, 't', 'O', 'c'}

// tempPackPrefixes begin the names of git's temporary pack files. git writes a pack, its .idx and
// its .rev under these names in the repository's objects/pack, whatever directory it then renames
// the pack into, so a git stopped while it writes a pack, a fetch's index-pack or a pass's
// `git pack-objects`, leaves them there.
var tempPackPrefixes = []string{"tmp_pack_", "tmp_idx_", "tmp_rev_"}

// listPacks returns every pack-<hash>.pack in objects/pack that has a .idx and no .keep (a pack
// index-pack is still writing carries a .keep and is skipped), with whether a .promisor marks it
// and how many objects its .idx holds.
func (r *repository) listPacks() ([]listedPack, error) {
	packDir := filepath.Join(r.dir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var packs []listedPack
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "pack-") || !strings.HasSuffix(name, ".pack") {
			continue
		}
		stem := strings.TrimSuffix(name, ".pack")
		if len(stem) == len("pack-") {
			continue
		}
		base := filepath.Join(packDir, stem)
		objects, err := idxObjects(base + ".idx")
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if _, err := os.Stat(base + ".keep"); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		promisor := true
		if _, err := os.Stat(base + ".promisor"); errors.Is(err, os.ErrNotExist) {
			promisor = false
		} else if err != nil {
			return nil, err
		}
		info, err := os.Stat(base + ".pack")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		packs = append(packs, listedPack{base: base, info: info, promisor: promisor, objects: objects})
	}
	return packs, nil
}

// packRemnants answers the files of objects/pack that belong to no pack git reads and to no pack a
// git is writing. Those are each pack-<hash>.* whose pack-<hash>.idx is missing and that has no
// pack-<hash>.keep: a pass that stopped while it installed its new pack, before the .idx, or while
// it moved a rolled pack aside, after the .idx, leaves such files, and a pack a fetch writes
// carries its .keep until its .idx is there. Those are also git's temporary pack files, each
// regular file whose name starts with tmp_pack_, tmp_idx_ or tmp_rev_ (tempPackPrefixes), which a
// stopped pass or fetch leaves: its caller, dropRolled, holds the fetch lock and the store's write
// lock, so no git that writes them is running.
func (r *repository) packRemnants() ([]string, error) {
	packDir := filepath.Join(r.dir, "objects", "pack")
	entries, err := os.ReadDir(packDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var remnants []string
	files := make(map[string][]string)
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if slices.ContainsFunc(tempPackPrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
			remnants = append(remnants, filepath.Join(packDir, name))
			continue
		}
		stem, _, ok := strings.Cut(name, ".")
		if ok && strings.HasPrefix(stem, "pack-") {
			files[stem] = append(files[stem], name)
		}
	}
	for stem, names := range files {
		if slices.Contains(names, stem+".idx") || slices.Contains(names, stem+".keep") {
			continue
		}
		for _, name := range names {
			remnants = append(remnants, filepath.Join(packDir, name))
		}
	}
	return remnants, nil
}

// idxObjects answers how many objects the pack index at path holds, from its version-2 header:
// idxMagic, the version 2, and 256 big-endian fan-out counts, the last of which counts every
// object. It answers -1 for an index of another version or shorter than that header.
func idxObjects(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var header [8 + 256*4]byte
	if _, err := io.ReadFull(f, header[:]); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return -1, nil
	} else if err != nil {
		return 0, err
	}
	if !bytes.Equal(header[:4], idxMagic) || binary.BigEndian.Uint32(header[4:8]) != 2 {
		return -1, nil
	}
	return int64(binary.BigEndian.Uint32(header[len(header)-4:])), nil
}

// rollUp answers the listed packs a maintenance pass rolls into one new pack: of the promisor
// packs with a version-2 index, sorted by object count, the lightest rollCount names. Every other
// pack stays as it is, so a pass rewrites only the small packs, those that came in since the
// packs above them were written.
func rollUp(packs []listedPack) []listedPack {
	var candidates []listedPack
	for _, p := range packs {
		if p.promisor && p.objects >= 0 {
			candidates = append(candidates, p)
		}
	}
	slices.SortStableFunc(candidates, func(a, b listedPack) int { return cmp.Compare(a.objects, b.objects) })
	weights := make([]int64, len(candidates))
	for i, p := range candidates {
		weights[i] = p.objects
	}
	return candidates[:rollCount(weights)]
}

// rollCount answers how many of the lightest packs, of weights sorted ascending, to roll into one,
// as git 2.47's split_pack_geometry (builtin/repack.c) splits them with factor 2. From the
// heaviest down, the packs that each weigh at least twice the next lighter one already form the
// progression; the split falls just above the first pair that does not, and then takes each next
// pack that weighs less than twice the roll-up so far, so the new pack keeps the progression with
// the packs above it. Rolling fewer than two packs would rewrite a pack into itself, so it answers
// 0 then. A pass so rolls what came in since the last one and, where that holds more than half
// the objects of a larger pack, that pack too, so each object is rewritten about log2 of the
// clone's growth times.
func rollCount(weights []int64) int {
	n := len(weights)
	if n == 0 {
		return 0
	}
	i := n - 1
	for ; i > 0; i-- {
		if weights[i] < 2*weights[i-1] {
			break
		}
	}
	split := i
	if split > 0 {
		split++
	}
	var total int64
	for _, w := range weights[:split] {
		total += w
	}
	for ; split < n && weights[split] < 2*total; split++ {
		total += weights[split]
	}
	if split < 2 {
		return 0
	}
	return split
}
