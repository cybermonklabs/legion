package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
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
		sizes := func(nameSize, descSize, tag uint32) []byte {
			var out []byte
			out = layout.order.AppendUint32(out, nameSize)
			out = layout.order.AppendUint32(out, descSize)
			out = layout.order.AppendUint32(out, tag)
			return out
		}
		note := func(name string, tag uint32, desc string) []byte {
			out := sizes(uint32(len(name)), uint32(len(desc)), tag)
			out = append(out, name...)
			out = append(out, desc...)
			for len(out)%4 != 0 {
				out = append(out, 0)
			}
			return out
		}
		goNote := func(id string) []byte { return note("Go\x00\x00", elfGoBuildIDTag, id) }
		grown := func(notes []byte, size int) []byte { return append(notes, make([]byte, size-len(notes))...) }
		wrappedNameSize := slices.Concat(sizes(0xfffffffd, 0, 0), goNote(goBuildID))
		wrappedDescSize := slices.Concat(sizes(4, 0xfffffff1, elfGoBuildIDTag), []byte("Go\x00\x00"))
		gnuThenGo := slices.Concat(note("GNU\x00", 3, goBuildID[:20]), goNote(goBuildID))
		for _, tc := range []struct {
			name       string
			section    string
			kind       uint32
			note       []byte
			segments   []noteSegment
			headersAt  int
			segmentsAt int
			noted      string
			goFails    bool
			id         string
		}{
			{name: "a go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(goBuildID)), noted: goBuildID, id: goBuildID},
			{name: "a rules_go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoBuildID), segments: segments(goNote(rulesGoBuildID)), noted: rulesGoBuildID, id: rulesGoBuildID},
			{name: "redacted", section: elfGoBuildIDSection, kind: noteKind, note: goNote("redacted"), segments: segments(goNote("redacted")), noted: "redacted"},
			{name: "empty", section: elfGoBuildIDSection, kind: noteKind, note: goNote(""), segments: segments(goNote(""))},
			{name: "rules_go's placeholder left unpatched", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoPlaceholder), segments: segments(goNote(rulesGoPlaceholder)), noted: rulesGoPlaceholder},
			{name: "a package's two chunks", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID[:41]), segments: segments(goNote(goBuildID[:41])), noted: goBuildID[:41]},
			{name: "a fifth chunk", section: elfGoBuildIDSection, kind: noteKind, note: goNote(fiveChunks), segments: segments(goNote(fiveChunks)), noted: fiveChunks},
			{name: "a chunk outside the alphabet", section: elfGoBuildIDSection, kind: noteKind, note: goNote(outsideTheAlphabet), segments: segments(goNote(outsideTheAlphabet)), noted: outsideTheAlphabet},
			{name: "another note name", section: elfGoBuildIDSection, kind: noteKind, note: note("GNU\x00", elfGoBuildIDTag, goBuildID), segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "another note tag", section: elfGoBuildIDSection, kind: noteKind, note: note("Go\x00\x00", 3, goBuildID), segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "a go build ID behind another note", section: elfGoBuildIDSection, kind: noteKind, note: gnuThenGo, segments: segments(gnuThenGo), noted: goBuildID},
			{name: "a description past the section", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)[:40], segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "a description without its padding", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)[:16+len(goBuildID)], segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "a section that is not a note", section: elfGoBuildIDSection, kind: 1, note: goNote(goBuildID), segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "no build ID section", section: ".note.gnu.build-id", kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "a go build ID only behind a program header", section: ".note", kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(goBuildID)), noted: goBuildID},
			{name: "a go build ID in the section alone", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)},
			{name: "a note segment without a go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(note("GNU\x00", 3, goBuildID[:20])), noted: goBuildID[:20]},
			{name: "another build ID in the note segment", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(rulesGoBuildID)), noted: rulesGoBuildID},
			{name: "another build ID first in the note segment", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(slices.Concat(goNote(rulesGoBuildID), goNote(goBuildID))), noted: rulesGoBuildID},
			{name: "a go build ID behind another note in the note segment", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(gnuThenGo), noted: goBuildID, id: goBuildID},
			{name: "a go build ID behind another note in a note segment aligned to 8 bytes", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: []noteSegment{{notes: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), make([]byte, 4), goNote(goBuildID)), align: 8}}, noted: goBuildID, id: goBuildID},
			{name: "a note segment description without its padding", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(goBuildID)[:16+len(goBuildID)]), noted: goBuildID},
			{name: "a go build ID behind a note whose name size wraps", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(wrappedNameSize, goNote(rulesGoBuildID)), noted: goBuildID, id: goBuildID},
			{name: "another build ID behind a note whose name size wraps", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoBuildID), segments: segments(wrappedNameSize, goNote(rulesGoBuildID)), noted: goBuildID},
			{name: "a go build ID whose description size wraps", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoBuildID), segments: segments(wrappedDescSize, goNote(rulesGoBuildID)), goFails: true},
			{name: "a note segment aligned past its own notes", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoBuildID), segments: []noteSegment{{notes: gnuThenGo, align: 0xfffffffffffffc01}, {notes: goNote(rulesGoBuildID), align: 4}}, segmentsAt: 0x400, goFails: true},
			{name: "a program header table at the end of the read window", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(goBuildID)), headersAt: elfHeadersWindow - 56, noted: goBuildID, id: goBuildID},
			{name: "a program header table past the read window", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(goNote(goBuildID)), headersAt: elfHeadersWindow, goFails: true},
			{name: "a note segment of 4,096 bytes", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(grown(goNote(goBuildID), elfNotesLimit)), noted: goBuildID, id: goBuildID},
			{name: "a note segment of 4,100 bytes", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(grown(goNote(goBuildID), elfNotesLimit+4)), noted: goBuildID},
			{name: "a note segment of 4,100 bytes before the go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(grown(note("GNU\x00", 3, goBuildID[:20]), elfNotesLimit+4), goNote(goBuildID)), noted: goBuildID},
			{name: "a go build ID behind a GNU note whose description size wraps", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(slices.Concat(sizes(4, 0xfffffffd, 3), []byte("GNU\x00"), goNote(goBuildID))), goFails: true},
			{name: "a go build ID behind an empty GNU note", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: segments(slices.Concat(sizes(4, 0, 3), []byte("GNU\x00"), goNote(goBuildID))), noted: goBuildID, id: goBuildID},
			{name: "a go build ID behind a note segment its alignment fills exactly", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: []noteSegment{{notes: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), make([]byte, 4)), align: 8}, {notes: goNote(goBuildID), align: 4}}, noted: goBuildID, id: goBuildID},
			{name: "a note segment whose alignment runs past its end", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), segments: []noteSegment{{notes: slices.Concat(note("GNU\x00", 3, goBuildID[:20]), make([]byte, 2)), align: 8}, {notes: goNote(goBuildID), align: 4}}, goFails: true},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(dir, layout.name+"-"+strings.ReplaceAll(tc.name, " ", "-"))
				contents := layout.executable(elfFixture{
					section:    tc.section,
					kind:       tc.kind,
					note:       tc.note,
					segments:   tc.segments,
					headersAt:  tc.headersAt,
					segmentsAt: tc.segmentsAt,
				})
				if err := os.WriteFile(path, contents, 0o600); err != nil {
					t.Fatal(err)
				}
				noted, notedErr := goBuildIDInNoteSegments(path)
				switch {
				case tc.goFails && notedErr == nil:
					t.Fatalf("the note segment walk holds %q, nil; want the walk of go tool buildid to fail", noted)
				case !tc.goFails && (notedErr != nil || noted != tc.noted):
					t.Fatalf("the note segment holds %q, %v; want %q", noted, notedErr, tc.noted)
				}
				sum := sha256.Sum256(contents)
				hash := hex.EncodeToString(sum[:])
				want := cmp.Or(tc.id, hash)
				got, err := resolveReleaseBuild("", func() (string, error) { return path, nil })
				if err != nil || got != want {
					t.Fatalf("resolveReleaseBuild = %q, %v; want %q, nil", got, err, want)
				}
				if got != hash && (notedErr != nil || got != noted) {
					t.Fatalf("resolveReleaseBuild named the build %q; go tool buildid's walk holds %q, %v", got, noted, notedErr)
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
	exe, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer exe.Close()
	data := make([]byte, 32*1024)
	if _, err := io.ReadFull(exe, data); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	if !bytes.HasPrefix(data, []byte("\x7fELF")) {
		return "", nil
	}
	return readELFNoteWalk(path, exe, data)
}

func readELFNoteWalk(name string, f *os.File, data []byte) (buildid string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			buildid, err = "", fmt.Errorf("walk %s: %v", name, recovered)
		}
	}()
	switch elf.Class(data[elf.EI_CLASS]) {
	case elf.ELFCLASS32:
		data[32], data[33], data[34], data[35] = 0, 0, 0, 0
		data[48] = 0
		data[49] = 0
	case elf.ELFCLASS64:
		data[40], data[41], data[42], data[43] = 0, 0, 0, 0
		data[44], data[45], data[46], data[47] = 0, 0, 0, 0
		data[60] = 0
		data[61] = 0
	}

	const goBuildIDTag = 4
	const gnuBuildIDTag = 3
	goNote := []byte("Go\x00\x00")
	gnuNote := []byte("GNU\x00")

	ef, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", name, err)
	}
	var gnu string
	for _, p := range ef.Progs {
		if p.Type != elf.PT_NOTE || p.Filesz < 16 {
			continue
		}

		var note []byte
		if p.Off+p.Filesz < uint64(len(data)) {
			note = data[p.Off : p.Off+p.Filesz]
		} else {
			if _, err := f.Seek(int64(p.Off), io.SeekStart); err != nil {
				return "", err
			}
			note = make([]byte, p.Filesz)
			if _, err := io.ReadFull(f, note); err != nil {
				return "", err
			}
		}

		filesz := p.Filesz
		off := p.Off
		for filesz >= 16 {
			nameSize := ef.ByteOrder.Uint32(note)
			valSize := ef.ByteOrder.Uint32(note[4:])
			tag := ef.ByteOrder.Uint32(note[8:])
			nname := note[12:16]
			if nameSize == 4 && 16+valSize <= uint32(len(note)) && tag == goBuildIDTag && bytes.Equal(nname, goNote) {
				return string(note[16 : 16+valSize]), nil
			}

			if nameSize == 4 && 16+valSize <= uint32(len(note)) && tag == gnuBuildIDTag && bytes.Equal(nname, gnuNote) {
				gnu = string(note[16 : 16+valSize])
			}

			nameSize = (nameSize + 3) &^ 3
			valSize = (valSize + 3) &^ 3
			notesz := uint64(12 + nameSize + valSize)
			if filesz <= notesz {
				break
			}
			off += notesz
			align := p.Align
			if align != 0 {
				alignedOff := (off + align - 1) &^ (align - 1)
				notesz += alignedOff - off
				off = alignedOff
			}
			filesz -= notesz
			note = note[notesz:]
		}
	}

	if gnu != "" {
		return gnu, nil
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

type noteSegment struct {
	notes []byte
	align uint64
}

type elfFixture struct {
	section    string
	kind       uint32
	note       []byte
	segments   []noteSegment
	headersAt  int
	segmentsAt int
}

func segments(notes ...[]byte) []noteSegment {
	out := make([]noteSegment, 0, len(notes))
	for _, each := range notes {
		out = append(out, noteSegment{notes: each, align: 4})
	}
	return out
}

func (layout elfLayout) executable(fixture elfFixture) []byte {
	const headerSize, programHeaderSize, sectionHeaderSize = 64, 56, 64
	names := "\x00.shstrtab\x00" + fixture.section + "\x00"
	namesAt := headerSize
	programHeadersAt := 0
	if len(fixture.segments) > 0 {
		programHeadersAt = cmp.Or(fixture.headersAt, headerSize)
		if programHeadersAt == headerSize {
			namesAt = headerSize + len(fixture.segments)*programHeaderSize
		}
	}
	contentsAt := namesAt + len(names)
	at := max(contentsAt+len(fixture.note), fixture.segmentsAt)
	segmentsAt := make([]int, len(fixture.segments))
	for i, segment := range fixture.segments {
		at = (at + 7) &^ 7
		segmentsAt[i] = at
		at += len(segment.notes)
	}
	tableAt := programHeadersAt
	if tableAt > headerSize {
		at = max((at+7)&^7, tableAt) + len(fixture.segments)*programHeaderSize
	}
	sectionsAt := (at + 7) &^ 7
	order := layout.order
	pad := func(out []byte, to int) []byte { return append(out, make([]byte, to-len(out))...) }
	out := []byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(layout.data), byte(elf.EV_CURRENT)}
	out = pad(out, elf.EI_NIDENT)
	out = order.AppendUint16(out, uint16(elf.ET_EXEC))
	out = order.AppendUint16(out, uint16(layout.machine))
	out = order.AppendUint32(out, uint32(elf.EV_CURRENT))
	out = order.AppendUint64(out, 0)
	out = order.AppendUint64(out, uint64(programHeadersAt))
	out = order.AppendUint64(out, uint64(sectionsAt))
	out = order.AppendUint32(out, 0)
	out = order.AppendUint16(out, headerSize)
	out = order.AppendUint16(out, programHeaderSize)
	out = order.AppendUint16(out, uint16(len(fixture.segments)))
	out = order.AppendUint16(out, sectionHeaderSize)
	out = order.AppendUint16(out, 3)
	out = order.AppendUint16(out, 1)
	programHeaders := func(out []byte) []byte {
		for i, segment := range fixture.segments {
			out = order.AppendUint32(out, uint32(elf.PT_NOTE))
			out = order.AppendUint32(out, uint32(elf.PF_R))
			out = order.AppendUint64(out, uint64(segmentsAt[i]))
			out = order.AppendUint64(out, 0)
			out = order.AppendUint64(out, 0)
			out = order.AppendUint64(out, uint64(len(segment.notes)))
			out = order.AppendUint64(out, uint64(len(segment.notes)))
			out = order.AppendUint64(out, segment.align)
		}
		return out
	}
	if tableAt == headerSize {
		out = programHeaders(out)
	}
	out = append(out, names...)
	out = append(out, fixture.note...)
	for i, segment := range fixture.segments {
		out = pad(out, segmentsAt[i])
		out = append(out, segment.notes...)
	}
	if tableAt > headerSize {
		out = pad(out, tableAt)
		out = programHeaders(out)
	}
	out = pad(out, sectionsAt)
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
	section(uint32(len("\x00.shstrtab\x00")), fixture.kind, contentsAt, len(fixture.note))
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
