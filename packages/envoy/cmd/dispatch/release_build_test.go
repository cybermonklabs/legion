package main

import (
	"cmp"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheReleaseBuildIsTheStampedCommitOrTheExecutablesHash(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const helloHash = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	const worldHash = "486ea46224d1bb4fb680f34f7c9ad96a8f24ec88be73ea8e5a6c65260e9cb8a7"
	dir := t.TempDir()
	hello := filepath.Join(dir, "hello")
	world := filepath.Join(dir, "world")
	if err := os.WriteFile(hello, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(world, []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, stamp, exe, want string }{
		{"stamped; executable not needed", commit, filepath.Join(dir, "absent"), commit},
		{"empty", "", hello, helloHash},
		{"non-hex", strings.Repeat("g", 40), hello, helloHash},
		{"uppercase", strings.ToUpper(commit), hello, helloHash},
		{"short", commit[:39], hello, helloHash},
		{"long", commit + "a", hello, helloHash},
		{"different executable", "", world, worldHash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveReleaseBuild(tc.stamp, func() (string, error) { return tc.exe, nil })
			if err != nil || got != tc.want {
				t.Fatalf("resolveReleaseBuild = %q, %v; want %q, nil", got, err, tc.want)
			}
		})
	}
}

func TestAnUnstampedReleaseBuildIsTheExecutablesContentBuildID(t *testing.T) {
	t.Parallel()
	const goBuildID = "0eoF_8Kbn56KMwUngIH3/vJNhg6rrbbKB0xcyFgAa/vtkh3AKQuV93Cs1VpIEH/hmni4o4wzztuqHQqKrSc"
	const rulesGoBuildID = "2cf24dba5fb0a30e26e8/3b2ac5b9e29e1b161e5c/1fa7425e73043362938b/98242cf24dba5fb0a30e"
	zeroSum := hex.EncodeToString(make([]byte, sha256.Size))
	zeroSum += zeroSum
	rulesGoPlaceholder := zeroSum[0:20] + "/" + zeroSum[20:40] + "/" + zeroSum[40:60] + "/" + zeroSum[60:80]
	fiveChunks := goBuildID + "/" + goBuildID[:20]
	outsideTheAlphabet := strings.Replace(goBuildID, "_", "+", 1)
	noteKind := uint32(elf.SHT_NOTE)
	dir := t.TempDir()
	for _, layout := range []elfLayout{
		{name: "little-endian", order: binary.LittleEndian, data: elf.ELFDATA2LSB, machine: elf.EM_X86_64},
		{name: "big-endian", order: binary.BigEndian, data: elf.ELFDATA2MSB, machine: elf.EM_S390},
	} {
		note := func(name string, tag uint32, desc string) []byte {
			var out []byte
			out = layout.order.AppendUint32(out, uint32(len(name)))
			out = layout.order.AppendUint32(out, uint32(len(desc)))
			out = layout.order.AppendUint32(out, tag)
			out = append(out, name...)
			out = append(out, desc...)
			for len(out)%4 != 0 {
				out = append(out, 0)
			}
			return out
		}
		goNote := func(id string) []byte { return note("Go\x00\x00", elfGoBuildIDTag, id) }
		for _, tc := range []struct {
			name    string
			section string
			kind    uint32
			note    []byte
			segment []byte
			align   uint64
			noted   string
			id      string
		}{
			{name: "a go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: goNote(goBuildID), noted: goBuildID, id: goBuildID},
			{name: "a rules_go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoBuildID), segment: goNote(rulesGoBuildID), noted: rulesGoBuildID, id: rulesGoBuildID},
			{name: "redacted", section: elfGoBuildIDSection, kind: noteKind, note: goNote("redacted"), segment: goNote("redacted"), noted: "redacted"},
			{name: "empty", section: elfGoBuildIDSection, kind: noteKind, note: goNote(""), segment: goNote("")},
			{name: "rules_go's placeholder left unpatched", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoPlaceholder), segment: goNote(rulesGoPlaceholder), noted: rulesGoPlaceholder},
			{name: "a package's two chunks", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID[:41]), segment: goNote(goBuildID[:41]), noted: goBuildID[:41]},
			{name: "a fifth chunk", section: elfGoBuildIDSection, kind: noteKind, note: goNote(fiveChunks), segment: goNote(fiveChunks), noted: fiveChunks},
			{name: "a chunk outside the alphabet", section: elfGoBuildIDSection, kind: noteKind, note: goNote(outsideTheAlphabet), segment: goNote(outsideTheAlphabet), noted: outsideTheAlphabet},
			{name: "another note name", section: elfGoBuildIDSection, kind: noteKind, note: note("GNU\x00", elfGoBuildIDTag, goBuildID), segment: goNote(goBuildID), noted: goBuildID},
			{name: "another note tag", section: elfGoBuildIDSection, kind: noteKind, note: note("Go\x00\x00", 3, goBuildID), segment: goNote(goBuildID), noted: goBuildID},
			{name: "a go build ID behind another note", section: elfGoBuildIDSection, kind: noteKind, note: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), goNote(goBuildID)), segment: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), goNote(goBuildID)), noted: goBuildID},
			{name: "a description past the section", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)[:40], segment: goNote(goBuildID), noted: goBuildID},
			{name: "a description without its padding", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)[:16+len(goBuildID)], segment: goNote(goBuildID), noted: goBuildID},
			{name: "a section that is not a note", section: elfGoBuildIDSection, kind: 1, note: goNote(goBuildID), segment: goNote(goBuildID), noted: goBuildID},
			{name: "no build ID section", section: ".note.gnu.build-id", kind: noteKind, note: goNote(goBuildID), segment: goNote(goBuildID), noted: goBuildID},
			{name: "a go build ID only behind a program header", section: ".note", kind: noteKind, note: goNote(goBuildID), segment: goNote(goBuildID), noted: goBuildID},
			{name: "a go build ID in the section alone", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)},
			{name: "a note segment without a go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: note("GNU\x00", 3, goBuildID[:20])},
			{name: "another build ID in the note segment", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: goNote(rulesGoBuildID), noted: rulesGoBuildID},
			{name: "another build ID first in the note segment", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: slices.Concat(goNote(rulesGoBuildID), goNote(goBuildID)), noted: rulesGoBuildID},
			{name: "a go build ID behind another note in the note segment", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), goNote(goBuildID)), noted: goBuildID, id: goBuildID},
			{name: "a go build ID behind another note in a note segment aligned to 8 bytes", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), make([]byte, 4), goNote(goBuildID)), align: 8, noted: goBuildID, id: goBuildID},
			{name: "a note segment description without its padding", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segment: goNote(goBuildID)[:16+len(goBuildID)], noted: goBuildID},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(dir, layout.name+"-"+strings.ReplaceAll(tc.name, " ", "-"))
				contents := layout.withSection(tc.section, tc.kind, tc.note, tc.segment, cmp.Or(tc.align, 4))
				if err := os.WriteFile(path, contents, 0o600); err != nil {
					t.Fatal(err)
				}
				if noted, err := goBuildIDInNoteSegments(path); err != nil || noted != tc.noted {
					t.Fatalf("the note segment holds %q, %v; want %q", noted, err, tc.noted)
				}
				want := tc.id
				if want == "" {
					sum := sha256.Sum256(contents)
					want = hex.EncodeToString(sum[:])
				}
				got, err := resolveReleaseBuild("", func() (string, error) { return path, nil })
				if err != nil || got != want {
					t.Fatalf("resolveReleaseBuild = %q, %v; want %q, nil", got, err, want)
				}
			})
		}
	}
}

func TestThisTestExecutablesReleaseBuildIsItsContentBuildIDOrItsHash(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := goBuildIDInNoteSegments(self)
	if err != nil {
		t.Fatal(err)
	}
	if !isContentBuildID(want) {
		exe, err := os.Open(self)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.New()
		_, copyErr := io.Copy(digest, exe)
		if err := errors.Join(copyErr, exe.Close()); err != nil {
			t.Fatal(err)
		}
		want = hex.EncodeToString(digest.Sum(nil))
	}
	got, err := resolveReleaseBuild("", os.Executable)
	if err != nil || got != want {
		t.Fatalf("resolveReleaseBuild = %q, %v; want %q", got, err, want)
	}
}

func goBuildIDInNoteSegments(path string) (string, error) {
	file, err := elf.Open(path)
	var formatErr *elf.FormatError
	if errors.As(err, &formatErr) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_NOTE || prog.Filesz < 16 {
			continue
		}
		notes, err := io.ReadAll(prog.Open())
		if err != nil {
			return "", err
		}
		for off := prog.Off; len(notes) >= 16; {
			nameSize, descSize, tag := file.ByteOrder.Uint32(notes), file.ByteOrder.Uint32(notes[4:]), file.ByteOrder.Uint32(notes[8:])
			if nameSize == 4 && 16+uint64(descSize) <= uint64(len(notes)) && tag == 4 && string(notes[12:16]) == "Go\x00\x00" {
				return string(notes[16 : 16+uint64(descSize)]), nil
			}
			size := 12 + (uint64(nameSize)+3)&^3 + (uint64(descSize)+3)&^3
			if uint64(len(notes)) <= size {
				break
			}
			off += size
			if prog.Align != 0 {
				aligned := (off + prog.Align - 1) &^ (prog.Align - 1)
				size += aligned - off
				off = aligned
			}
			if size > uint64(len(notes)) {
				break
			}
			notes = notes[size:]
		}
	}
	return "", nil
}

func isContentBuildID(id string) bool {
	chunks := strings.Split(id, "/")
	for _, chunk := range chunks {
		if len(chunk) != 20 || strings.Trim(chunk, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	return len(chunks) == 4 && strings.Trim(id, "0/") != ""
}

type elfLayout struct {
	name    string
	order   binary.AppendByteOrder
	data    elf.Data
	machine elf.Machine
}

func (layout elfLayout) withSection(name string, kind uint32, contents, segment []byte, align uint64) []byte {
	const headerSize, programHeaderSize, sectionHeaderSize = 64, 56, 64
	programHeaders, programHeadersAt := 0, 0
	if segment != nil {
		programHeaders, programHeadersAt = 1, headerSize
	}
	names := "\x00.shstrtab\x00" + name + "\x00"
	namesAt := headerSize + programHeaders*programHeaderSize
	contentsAt := namesAt + len(names)
	segmentAt := (contentsAt + len(contents) + 7) &^ 7
	sectionsAt := (segmentAt + len(segment) + 7) &^ 7
	order := layout.order
	out := []byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(layout.data), byte(elf.EV_CURRENT)}
	out = append(out, make([]byte, elf.EI_NIDENT-len(out))...)
	out = order.AppendUint16(out, uint16(elf.ET_EXEC))
	out = order.AppendUint16(out, uint16(layout.machine))
	out = order.AppendUint32(out, uint32(elf.EV_CURRENT))
	out = order.AppendUint64(out, 0)
	out = order.AppendUint64(out, uint64(programHeadersAt))
	out = order.AppendUint64(out, uint64(sectionsAt))
	out = order.AppendUint32(out, 0)
	out = order.AppendUint16(out, headerSize)
	out = order.AppendUint16(out, programHeaderSize)
	out = order.AppendUint16(out, uint16(programHeaders))
	out = order.AppendUint16(out, sectionHeaderSize)
	out = order.AppendUint16(out, 3)
	out = order.AppendUint16(out, 1)
	if segment != nil {
		out = order.AppendUint32(out, uint32(elf.PT_NOTE))
		out = order.AppendUint32(out, uint32(elf.PF_R))
		out = order.AppendUint64(out, uint64(segmentAt))
		out = order.AppendUint64(out, 0)
		out = order.AppendUint64(out, 0)
		out = order.AppendUint64(out, uint64(len(segment)))
		out = order.AppendUint64(out, uint64(len(segment)))
		out = order.AppendUint64(out, align)
	}
	out = append(out, names...)
	out = append(out, contents...)
	out = append(out, make([]byte, segmentAt-len(out))...)
	out = append(out, segment...)
	out = append(out, make([]byte, sectionsAt-len(out))...)
	section := func(nameAt, kind uint32, at, size int) {
		out = order.AppendUint32(out, nameAt)
		out = order.AppendUint32(out, kind)
		out = order.AppendUint64(out, 0)
		out = order.AppendUint64(out, 0)
		out = order.AppendUint64(out, uint64(at))
		out = order.AppendUint64(out, uint64(size))
		out = order.AppendUint32(out, 0)
		out = order.AppendUint32(out, 0)
		out = order.AppendUint64(out, 1)
		out = order.AppendUint64(out, 0)
	}
	section(0, uint32(elf.SHT_NULL), 0, 0)
	section(1, uint32(elf.SHT_STRTAB), namesAt, len(names))
	section(uint32(len("\x00.shstrtab\x00")), kind, contentsAt, len(contents))
	return out
}

func TestTheReleaseBuildPreservesExecutableErrors(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "executable")
	if err := os.WriteFile(path, []byte("executable contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	lookupErr := errors.New("executable lookup failed")
	for _, tc := range []struct {
		name, path string
		lookupErr  error
		wantErr    error
	}{
		{name: "lookup", lookupErr: lookupErr, wantErr: lookupErr},
		{name: "lookup returned a path", path: path, lookupErr: lookupErr, wantErr: lookupErr},
		{name: "open", path: path + ".absent", wantErr: os.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveReleaseBuild("", func() (string, error) { return tc.path, tc.lookupErr })
			if got != "" || !errors.Is(err, tc.wantErr) {
				t.Fatalf("resolveReleaseBuild = %q, %v; want an empty ID and %v", got, err, tc.wantErr)
			}
		})
	}
}
