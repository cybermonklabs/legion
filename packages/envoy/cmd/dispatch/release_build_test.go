package main

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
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
			segment bool
			id      string
		}{
			{name: "a go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID), id: goBuildID},
			{name: "a rules_go build ID", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoBuildID), id: rulesGoBuildID},
			{name: "redacted", section: elfGoBuildIDSection, kind: noteKind, note: goNote("redacted")},
			{name: "empty", section: elfGoBuildIDSection, kind: noteKind, note: goNote("")},
			{name: "rules_go's placeholder left unpatched", section: elfGoBuildIDSection, kind: noteKind, note: goNote(rulesGoPlaceholder)},
			{name: "a package's two chunks", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID[:41])},
			{name: "a fifth chunk", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID + "/" + goBuildID[:20])},
			{name: "a chunk outside the alphabet", section: elfGoBuildIDSection, kind: noteKind, note: goNote(strings.Replace(goBuildID, "_", "+", 1))},
			{name: "another note name", section: elfGoBuildIDSection, kind: noteKind, note: note("GNU\x00", elfGoBuildIDTag, goBuildID)},
			{name: "another note tag", section: elfGoBuildIDSection, kind: noteKind, note: note("Go\x00\x00", 3, goBuildID)},
			{name: "a go build ID behind another note", section: elfGoBuildIDSection, kind: noteKind, note: append(note("GNU\x00", 3, goBuildID[:20]), goNote(goBuildID)...), segment: true},
			{name: "a description past the section", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)[:40]},
			{name: "a description without its padding", section: elfGoBuildIDSection, kind: noteKind, note: goNote(goBuildID)[:16+len(goBuildID)]},
			{name: "a section that is not a note", section: elfGoBuildIDSection, kind: 1, note: goNote(goBuildID)},
			{name: "no build ID section", section: ".note.gnu.build-id", kind: noteKind, note: goNote(goBuildID)},
			{name: "a go build ID only behind a program header", section: ".note", kind: noteKind, note: goNote(goBuildID), segment: true},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(dir, layout.name+"-"+strings.ReplaceAll(tc.name, " ", "-"))
				contents := layout.withSection(tc.section, tc.kind, tc.note, tc.segment)
				if err := os.WriteFile(path, contents, 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.segment {
					if id, err := goBuildIDInNoteSegments(path); err != nil || id != goBuildID {
						t.Fatalf("the note segment holds %q, %v; want %q", id, err, goBuildID)
					}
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
		if prog.Type != elf.PT_NOTE {
			continue
		}
		notes, err := io.ReadAll(prog.Open())
		if err != nil {
			return "", err
		}
		for len(notes) >= 12 {
			nameSize, descSize, tag := file.ByteOrder.Uint32(notes), file.ByteOrder.Uint32(notes[4:]), file.ByteOrder.Uint32(notes[8:])
			descAt := 12 + (uint64(nameSize)+3)&^3
			end := descAt + (uint64(descSize)+3)&^3
			if end > uint64(len(notes)) {
				break
			}
			if tag == 4 && string(notes[12:12+nameSize]) == "Go\x00\x00" {
				return string(notes[descAt : descAt+uint64(descSize)]), nil
			}
			notes = notes[end:]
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

func (layout elfLayout) withSection(name string, kind uint32, contents []byte, segment bool) []byte {
	const headerSize, programHeaderSize, sectionHeaderSize = 64, 56, 64
	programHeaders, programHeadersAt := 0, 0
	if segment {
		programHeaders, programHeadersAt = 1, headerSize
	}
	names := "\x00.shstrtab\x00" + name + "\x00"
	namesAt := headerSize + programHeaders*programHeaderSize
	contentsAt := namesAt + len(names)
	sectionsAt := (contentsAt + len(contents) + 7) &^ 7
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
	if segment {
		out = order.AppendUint32(out, uint32(elf.PT_NOTE))
		out = order.AppendUint32(out, uint32(elf.PF_R))
		out = order.AppendUint64(out, uint64(contentsAt))
		out = order.AppendUint64(out, 0)
		out = order.AppendUint64(out, 0)
		out = order.AppendUint64(out, uint64(len(contents)))
		out = order.AppendUint64(out, uint64(len(contents)))
		out = order.AppendUint64(out, 4)
	}
	out = append(out, names...)
	out = append(out, contents...)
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
