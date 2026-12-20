package bep_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

type nativePair struct{ BEP, ExecLog string }

// stage redirects captured report references into a test-owned testlogs directory.
func stage(t *testing.T, shape string, edit func(event map[string]any)) nativePair {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, filepath.Join(shapeDir(shape), "testlogs"), filepath.Join(dir, "testlogs"))
	data, err := os.ReadFile(filepath.Join(shapeDir(shape), "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := ""
	for _, r := range readShape(t, shape).TestResults {
		for _, o := range r.Outputs {
			if before, _, ok := strings.Cut(o.URI, "/testlogs/"); ok && root == "" {
				root = before + "/testlogs/"
			}
		}
	}
	if root == "" {
		t.Fatalf("%s/bep.json names no file under a testlogs directory", shape)
	}
	data = bytes.ReplaceAll(data, []byte(root), []byte("file://"+filepath.Join(dir, "testlogs")+"/"))
	in := nativePair{BEP: filepath.Join(dir, "bep.json"), ExecLog: filepath.Join(shapeDir(shape), "execution-log.binpb.zst")}
	if err := os.WriteFile(in.BEP, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		editEvents(t, in.BEP, edit)
	}
	return in
}

func editEvents(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(nil, 16<<20)
	for s.Scan() {
		var event map[string]any
		if err := json.Unmarshal(s.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		edit(event)
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(append(line, '\n'))
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testResultOf(event map[string]any, label string) map[string]any {
	id, _ := event["id"].(map[string]any)
	tr, _ := id["testResult"].(map[string]any)
	if tr == nil || tr["label"] != label {
		return nil
	}
	payload, _ := event["testResult"].(map[string]any)
	return payload
}

func TestInlineAndURIReportsResolveToTheirOwnResult(t *testing.T) {
	t.Parallel()
	inline := []byte("<testsuites>inline</testsuites>\n")
	dir := copyResults(t, "executed")
	events := filepath.Join(dir, "bep.json")
	editEvents(t, events, func(event map[string]any) {
		if tr := testResultOf(event, "//:reports_test"); tr != nil {
			ref := tr["testActionOutput"].([]any)[1].(map[string]any)
			delete(ref, "uri")
			ref["contents"] = inline
		}
		if tr := testResultOf(event, "//:pass_test"); tr != nil {
			ref := tr["testActionOutput"].([]any)[1].(map[string]any)
			delete(ref, "uri")
			ref["symlinkTargetPath"] = "../elsewhere/test.xml"
		}
	})
	stream, err := bep.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}
	// Alter the captured artifact in place, without depending on the retired collector.
	editManifest(t, dir, func(m *bep.Manifest) {
		for i := range m.Results {
			r := &m.Results[i]
			if r.Result.Label != "//:reports_test" && r.Result.Label != "//:pass_test" {
				continue
			}
			rep := &r.Reports[1]
			rep.Reference = stream.TestResults[i].Outputs[1]
			path := filepath.Join(dir, filepath.FromSlash(rep.Path))
			if r.Result.Label == "//:reports_test" {
				if err := os.WriteFile(path, inline, 0o644); err != nil {
					t.Fatal(err)
				}
				rep.SHA256, rep.Bytes, err = bep.FileDigest(path)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				rep.SymlinkTarget = "../elsewhere/test.xml"
				rep.SHA256, rep.Bytes = "", 0
				if err := os.Symlink(rep.SymlinkTarget, path); err != nil {
					t.Fatal(err)
				}
			}
			for d := range m.Directories {
				for j := range m.Directories[d].Members {
					mem := &m.Directories[d].Members[j]
					if mem.Path == rep.Path {
						mem.SHA256, mem.Bytes, mem.SymlinkTarget = rep.SHA256, rep.Bytes, rep.SymlinkTarget
					}
				}
			}
		}
	})
	a, err := bep.ReadArtifact(dir)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[bep.FileKind]int{}
	for i, r := range a.Manifest.Results {
		tr := a.Stream.TestResults[i]
		for j, rep := range r.Reports {
			if r.Result != tr.ID || r.Event != tr.Event || !rep.Reference.Equal(tr.Outputs[j]) {
				t.Errorf("%s %s resolves to %+v event %d, not its own result", r.Result.Label, rep.Reference.Name, r.Result, r.Event)
			}
			kinds[rep.Reference.Kind]++
			path := filepath.Join(dir, filepath.FromSlash(rep.Path))
			switch rep.Reference.Kind {
			case bep.FileContents:
				data, err := a.ReadReport(tr, j)
				if err != nil || !bytes.Equal(data, inline) || r.Result.Label != "//:reports_test" {
					t.Errorf("the inline report of %s: %q (%v)", r.Result.Label, data, err)
				}
			case bep.FileSymlink:
				link, err := os.Readlink(path)
				if err != nil || link != "../elsewhere/test.xml" || r.Result.Label != "//:pass_test" {
					t.Errorf("the symlink report of %s: %q (%v)", r.Result.Label, link, err)
				}
			case bep.FileURI:
				source := strings.TrimPrefix(rep.Reference.URI, "file://")
				if !strings.Contains(source, "/testlogs/"+map[string]string{"//:pass_test": "pass_test/", "//:reports_test": "reports_test/", ext: "external/ext+/ext_test/"}[r.Result.Label]) {
					t.Errorf("%s: a URI report of another test, %s", r.Result.Label, source)
				}
			}
		}
	}
	if kinds[bep.FileContents] != 1 || kinds[bep.FileSymlink] != 1 || kinds[bep.FileURI] == 0 {
		t.Errorf("report kinds %v, want one inline, one symlink and the URIs", kinds)
	}
	editManifest(t, dir, func(m *bep.Manifest) {
		var reports, pass *bep.ResultReports
		for i := range m.Results {
			switch m.Results[i].Result.Label {
			case "//:reports_test":
				reports = &m.Results[i]
			case "//:pass_test":
				pass = &m.Results[i]
			}
		}
		reports.Reports[1], pass.Reports[1] = pass.Reports[1], reports.Reports[1]
	})
	requireRefused(t, dir, "the inline and the symlink report exchanged between their results", "and the event's reference 1 is")
}
