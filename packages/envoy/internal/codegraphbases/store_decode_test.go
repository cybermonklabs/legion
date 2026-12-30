package codegraphbases

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const decodeAuditEngine = "c27407fd350b437894d7a8675827a2f40254bd50ab30623078e207586903ba2c"

func TestStoreReadersRejectCaseAliases(t *testing.T) {
	const job = "cgb-update-7f3a9c"
	const listJob = "cgb-list-7f3a9c"
	const listRun = "2bd1f467-0f52-4bfb-8368-443829cd10d5"
	index := string(readObjectGolden(t, "index"))
	manifest := string(readObjectGolden(t, "manifest"))
	manifestWithInput := func(input string) string {
		return strings.Replace(manifest, `"resolutionInputs": [`, `"resolutionInputs": [`+input+`,`, 1)
	}
	manifestWithExtractionContext := strings.Replace(manifest, `"extractionInputs":`, fmt.Sprintf(`"extractionContextDigest":%q,"extractionInputs":`, decodeAuditEngine), 1)
	receipt := string(readObjectGolden(t, "run-result"))
	listReceipt := string(readObjectGolden(t, "list-run-result"))
	listReceiptWithPhase := strings.Replace(listReceipt, `"phases": []`, `"phases": [{"step":"publish","start":"2027-01-05T10:00:00Z","end":"2027-01-05T10:00:01Z"}]`, 1)
	sources := `{"revision":8,"sources":[{"repositoryId":123456789,"repo":"github.com/example/widget","defaultBranch":"main"}]}`
	registration := fmt.Sprintf(`{"hash":%q,"release":"v1.0.0","settings":[],"settings_digest":%q,"buckets":{"west":"example-west","east":"example-east"},"state":"active","test":false}`, decodeAuditEngine, decodeAuditEngine)
	engine := fmt.Sprintf(`{"engine":{"cli":"1.0.0","extension":null,"Extension":{"key":1},"settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":1000,"extension":true,"Extension":false}},"hash":%q}`, decodeAuditEngine)
	status := `{"indexPath":"CHECKOUT/.codegraph","mode":"shared","state":"ready","contentCheck":"match","unreadable":[]}`
	marks := `{"v1/github.com/example/widget/repositories/123456789":{"example-west":123}}`

	readIndex := func(t *testing.T, body string) error {
		fake, store := newObjectTestStore(t)
		name, err := IndexObjectName(objectTestRepo, objectTestRepositoryID, decodeAuditEngine)
		if err != nil {
			t.Fatal(err)
		}
		fake.put(name, []byte(body))
		_, _, err = store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, decodeAuditEngine)
		return err
	}
	readSources := func(t *testing.T, body string) error {
		fake, store := newObjectTestStore(t)
		fake.put(SourcesObjectName, []byte(body))
		_, _, err := store.ReadSources(t.Context(), objectTestBucket)
		return err
	}
	readReceipt := func(t *testing.T, body string) error {
		fake, store := newObjectTestStore(t)
		name, err := RunResultObjectName(objectTestRepo, objectTestRepositoryID, decodeAuditEngine, job, objectTestPodUID)
		if err != nil {
			t.Fatal(err)
		}
		version := fake.put(name, []byte(body))
		_, err = store.ReadRunResultVersion(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, decodeAuditEngine, job, objectTestPodUID, version)
		return err
	}
	readListReceipt := func(t *testing.T, body string) error {
		fake, store := newObjectTestStore(t)
		name, err := ListRunResultObjectName(listRun, listJob, objectTestPodUID)
		if err != nil {
			t.Fatal(err)
		}
		version := fake.put(name, []byte(body))
		_, err = store.ReadListRunResult(t.Context(), objectTestBucket, listRun, listJob, objectTestPodUID, version)
		return err
	}
	for _, tc := range []struct {
		name, canonical, member, alias string
		read                           func(*testing.T, string) error
	}{
		{"engine registration", registration, `"state":"active"`, `"state":"retired","State":"active"`, auditReadEngineRegistration},
		{"runtime engine identity", engine, `"engine"`, `"Engine":{},"engine"`, auditReadEngineID},
		{"image engine identity", engine, `"engine"`, `"Engine":{},"engine"`, auditReadImageEngineID},
		{"runtime engine descriptor", engine, `"cli"`, `"Cli":"bad","cli"`, auditReadEngineID},
		{"image engine descriptor", engine, `"cli"`, `"Cli":"bad","cli"`, auditReadImageEngineID},
		{"engine descriptor settings", engine, `"CODEGRAPH_PARSE_TIMEOUT_MS"`, `"codegraph_parse_timeout_ms"`, auditReadEngineID},
		{"retirement status", status, `"state":"ready"`, `"state":"disabled","State":"ready"`, auditReadRetirementStatus},
		{"index envelope", index, `"entries"`, `"Entries":[],"entries"`, readIndex},
		{"index engine metadata", index, `"release"`, `"Release":"wrong","release"`, readIndex},
		{"index entry", index, `"runSequence"`, `"RunSequence":-1,"runSequence"`, readIndex},
		{"index entry withdrawal", index, `"withdrawn": false`, `"Withdrawn":true,"withdrawn": false`, readIndex},
		{"index object reference", index, `"objectGeneration"`, `"ObjectGeneration":-1,"objectGeneration"`, readIndex},
		{"index digest", index, `"raw": {"size"`, `"raw": {"Size":0,"size"`, readIndex},
		{"index retirement record", index, `"leftAt"`, `"LeftAt":null,"leftAt"`, readIndex},
		{"source list", sources, `"revision"`, `"Revision":0,"revision"`, readSources},
		{"source list row", sources, `"defaultBranch"`, `"DefaultBranch":"wrong","defaultBranch"`, readSources},
		{"repo run receipt", receipt, `"attempt"`, `"Attempt":0,"attempt"`, readReceipt},
		{"receipt parent", receipt, `"bucket"`, `"Bucket":"wrong","bucket"`, readReceipt},
		{"receipt bucket result", receipt, `"result"`, `"Result":"wrong","result"`, readReceipt},
		{"receipt phase", receipt, `"step"`, `"Step":"wrong","step"`, readReceipt},
		{"list run receipt", listReceipt, `"listRevision"`, `"ListRevision":0,"listRevision"`, readListReceipt},
		{"list receipt bucket result", listReceipt, `"result"`, `"Result":"wrong","result"`, readListReceipt},
		{"list receipt phase", listReceiptWithPhase, `"step"`, `"Step":"wrong","step"`, readListReceipt},
		{"sealed manifest", manifest, `"repositoryId"`, `"RepositoryId":0,"repositoryId"`, auditReadSealedManifest},
		{"manifest engine descriptor", manifest, `"cli"`, `"CLI":"bad","cli"`, auditReadSealedManifest},
		{"manifest extraction inputs", manifest, `"extractionInputs"`, `"ExtractionInputs"`, auditReadSealedManifest},
		{"manifest extraction context digest", manifestWithExtractionContext, `"extractionContextDigest"`, `"ExtractionContextDigest"`, auditReadSealedManifest},
		{"manifest resolver input v2", manifest, `"detail"`, `"Detail":"bad","detail"`, auditReadSealedManifest},
		{"manifest operation witness", manifest, `"digest"`, `"Digest":"bad","digest"`, auditReadSealedManifest},
		{"manifest resolver operation", manifest, `"profile"`, `"Profile":"bad","profile"`, auditReadSealedManifest},
		{"manifest readText operation", manifestWithInput(`{"op":{"op":"readText","path":"foo","profile":"resolver","maxBytes":4096},"digest":"fixture"}`), `"maxBytes"`, `"MaxBytes"`, auditReadSealedManifest},
		{"manifest kind operation", manifestWithInput(`{"op":{"op":"kind","path":"foo","profile":"resolver"},"digest":"fixture"}`), `"path":"foo"`, `"Path":"foo"`, auditReadSealedManifest},
		{"manifest list operation", manifestWithInput(`{"op":{"op":"list","path":".","profile":"resolver","entries":"file","skip":["ignored"],"dot":false},"digest":"fixture"}`), `"entries"`, `"Entries"`, auditReadSealedManifest},
		{"manifest package-location operation", manifestWithInput(`{"op":{"op":"derived","name":"package-location","path":".","profile":"resolver","packageName":"@fixture/tool","extension":"CaseSensitive","Extension":"other"},"digest":"fixture","extension":0,"Extension":1}`), `"packageName"`, `"PackageName"`, auditReadSealedManifest},
		{"manifest file record", manifest, `"files": [{"path"`, `"files": [{"Path":"wrong","path"`, auditReadSealedManifest},
		{"manifest file size", manifest, `"size"`, `"Size"`, auditReadSealedManifest},
		{"manifest file content hash", manifest, `"contentHash"`, `"ContentHash"`, auditReadSealedManifest},
		{"manifest file language", manifest, `"language"`, `"Language"`, auditReadSealedManifest},
		{"local manifest", manifest, `"repositoryId"`, `"RepositoryId":0,"repositoryId"`, auditReadJSONFile[Manifest]},
		{"shared config", `{"store":"bases","repositories":[],"listRevision":8,"buckets":{}}`, `"listRevision"`, `"ListRevision":0,"listRevision"`, auditReadJSONFile[sharedConfig]},
		{"baked source list", `{"revision":8,"sources":[],"buckets":{}}`, `"revision"`, `"Revision":0,"revision"`, auditReadJSONFile[imageSources]},
		{"prepare registration", `{"checkout":"/checkout","generation":"g","engine":"engine","lastCommand":1}`, `"checkout"`, `"Checkout":"/other","checkout"`, auditReadJSONFile[checkoutRegistration]},
		{"installed selection", `{"generation":"g","runSequence":1}`, `"runSequence"`, `"RunSequence":0,"runSequence"`, auditReadJSONFile[Entry]},
		{"pending legacy deletion", `{"checkout":"/checkout"}`, `"checkout"`, `"Checkout":"/other","checkout"`, auditReadJSONFile[pendingIndexDeletion]},
		{"withdrawal clock repository", marks, `"v1/github.com/example/widget/repositories/123456789"`, `"V1/github.com/example/widget/repositories/123456789":{},"v1/github.com/example/widget/repositories/123456789"`, auditReadMarksClock},
		{"withdrawal clock bucket", marks, `"example-west"`, `"Example-West":456,"example-west"`, auditReadMarksClock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.read(t, tc.canonical); err != nil {
				t.Fatalf("canonical record rejected: %v", err)
			}
			if !strings.Contains(tc.canonical, tc.member) {
				t.Fatal("canonical fixture did not contain the field being changed")
			}
			if err := tc.read(t, strings.Replace(tc.canonical, tc.member, tc.alias, 1)); err == nil {
				t.Error("reader accepted a noncanonical field name")
			}
		})
	}
}

func auditReadEngineRegistration(t *testing.T, body string) error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, body)
	}))
	defer server.Close()
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_URL", server.URL+"/registration")
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_TOKEN", "")
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_TEST", "false")
	_, err := readEngineRegistration(t.Context(), BucketPair{"west": "example-west", "east": "example-east"}, decodeAuditEngine)
	return err
}

func auditEngineProgram(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\ncat <<'RECORD'\n"+body+"\nRECORD\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func auditReadEngineID(t *testing.T, body string) error {
	t.Helper()
	c := Consumer{CodeGraph: auditEngineProgram(t, "codegraph", body)}
	_, err := c.Engine(t.Context())
	return err
}

func auditReadImageEngineID(t *testing.T, body string) error {
	t.Helper()
	path := auditEngineProgram(t, "docker", body)
	t.Setenv("PATH", filepath.Dir(path)+string(os.PathListSeparator)+os.Getenv("PATH"))
	envFile := filepath.Join(t.TempDir(), "consumer.env")
	if err := os.WriteFile(envFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ImageEngine(t.Context(), "example-image", envFile)
	return err
}

func auditReadRetirementStatus(t *testing.T, body string) error {
	t.Helper()
	checkout := t.TempDir()
	c := Consumer{CodeGraph: auditEngineProgram(t, "codegraph", strings.ReplaceAll(body, "CHECKOUT", checkout))}
	_, err := c.retirementStatus(t.Context(), checkout, true)
	return err
}

func auditReadSealedManifest(t *testing.T, body string) error {
	t.Helper()
	_, err := readSealedObjectManifest(bytes.NewBufferString(body))
	return err
}

func auditReadJSONFile[T any](t *testing.T, body string) error {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(filename, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := readJSONFile[T](filename)
	return err
}

func auditReadMarksClock(t *testing.T, body string) error {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marks-read"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return updateMarksRead(t.Context(), dir, nil)
}
