package main

// Surface 10: ruling 213 on the direct source route, with the real binary. Tester scratch only,
// never merged. Every value is invented (rulings 102 and 145).

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/sourcetarget"
)

const githubAPIHost = "api.github.com"

// githubFixture answers the builder's repository lookup (GET /repositories/<id>). The binary
// reaches it through a CONNECT proxy (HTTPS_PROXY) over TLS with a certificate that a fixture CA
// signs, and trusts that CA through SSL_CERT_FILE. The proxy tunnels only to the GitHub API host
// name, and to the fixture server, so no request leaves the pod.
type githubFixture struct {
	api, proxy *httptest.Server
	lookups    atomic.Int32
	refused    atomic.Int32
}

func (h *harness) startGitHub() error {
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "s4 tester fixture CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: githubAPIHost},
		DNSNames: []string{githubAPIHost}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	caFile := filepath.Join(h.work, "fixture-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0600); err != nil {
		return err
	}
	g := &githubFixture{}
	g.api = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.lookups.Add(1)
		if r.Method == http.MethodGet && r.URL.Path == "/repositories/"+strconv.FormatInt(repoID, 10) {
			writeJSON(w, map[string]any{"id": repoID, "full_name": strings.TrimPrefix(repo, "github.com/")})
			return
		}
		http.NotFound(w, r)
	}))
	g.api.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	g.api.StartTLS()
	g.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != githubAPIHost+":443" {
			g.refused.Add(1)
			http.Error(w, "the fixture proxy tunnels only to the GitHub API host", http.StatusForbidden)
			return
		}
		upstream, err := net.Dial("tcp", g.api.Listener.Addr().String())
		if err != nil {
			http.Error(w, "fixture upstream unavailable", http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buffered, err := hijacker.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			_, _ = io.Copy(upstream, buffered)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
	}))
	h.gh = g
	h.extraEnv = append(h.extraEnv, "HTTPS_PROXY="+g.proxy.URL, "https_proxy="+g.proxy.URL, "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE="+caFile)
	return nil
}

// installGitWrapper puts a git on the binary's PATH that sends each fetch of
// https://github.com/example/widget to the local fixture origin (url.insteadOf, file protocol)
// and logs its arguments, and runs every other Git command unchanged. It is the seam of the
// builder's own source_target_test.go.
func (h *harness) installGitWrapper() error {
	real, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	dir := filepath.Join(h.work, "gitbin")
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	h.fetchLog = filepath.Join(h.work, "fetches.log")
	wrapper := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *' fetch '*) printf '%%s\n' "$*" >> '%s'; exec env GIT_ALLOW_PROTOCOL=file '%s' -c 'url.file://%s.insteadOf=https://%s' "$@";;
  *) exec '%s' "$@";;
esac
`, h.fetchLog, real, h.origin, repo, real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(wrapper), 0700); err != nil {
		return err
	}
	h.extraEnv = append(h.extraEnv, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return nil
}

func (h *harness) advanceMain(body string) (string, error) {
	if err := os.WriteFile(filepath.Join(h.origin, "tracked"), []byte(body), 0600); err != nil {
		return "", err
	}
	if _, err := gitRun(h.origin, "add", "tracked"); err != nil {
		return "", err
	}
	if _, err := gitRun(h.origin, "commit", "-qm", body); err != nil {
		return "", err
	}
	return gitRun(h.origin, "rev-parse", "refs/heads/main")
}

func readLines(path string) []string {
	body, err := os.ReadFile(path)
	if err != nil || len(body) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
}

func linesFrom(path string, n int) []string {
	lines := readLines(path)
	if n >= len(lines) {
		return nil
	}
	return lines[n:]
}

type s10Want struct {
	exitZero     bool
	builds       []string // commit argument of each engine build, as labels
	heads        []string // checkout HEAD at each engine build, as labels (nil: not checked)
	fetches      []string // ref of each Git fetch: "main" for refs/heads/main, else the commit's label
	target       string   // run result targetCommit (brief item d)
	record       string   // commit that each bucket's target record names after the step
	recordWrites bool     // this step creates the record in both buckets, before any engine build
	skipped      bool     // both bucket results are "skipped"
	index        []string // commits that each index lists after the step, in order
}

type s10Step struct {
	name, item string
	run        string
	job, pod   string
	attempt    int
	sequence   int64
	commit     string
	fail       bool
	want       s10Want
}

type s10Check struct {
	name, item, want, got string
	ok                    bool
}

func listText(values []string) string { return "[" + strings.Join(values, " ") + "]" }

// targetStep runs one attempt and prints its facts, one CHECK line per expectation and a
// VERDICT line. It returns the checks.
func (h *harness) targetStep(variant string, st s10Step, label func(string) string) ([]s10Check, error) {
	h.job, h.pod = st.job, st.pod
	if st.fail {
		if err := os.WriteFile(h.failMark, nil, 0600); err != nil {
			return nil, err
		}
	} else if err := os.Remove(h.failMark); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	tip, err := gitRun(h.origin, "rev-parse", "refs/heads/main")
	if err != nil {
		return nil, err
	}
	req := h.request("direct")
	req["run"], req["attempt"], req["runSequence"] = st.run, st.attempt, st.sequence
	req["archiveSHA256"] = fmt.Sprintf("%x", sha256.Sum256(h.archive))
	req["releaseBaseURL"] = h.server.URL + "/release/"
	requested := "empty"
	if st.commit != "" {
		req["commit"] = st.commit
		requested = label(st.commit)
	}
	path, err := h.writeRequest(req)
	if err != nil {
		return nil, err
	}
	recordName, err := sourcetarget.ObjectName(repo, repoID, h.engine.Hash, st.run)
	if err != nil {
		return nil, err
	}
	resultName, err := codegraphbases.RunResultObjectName(repo, repoID, h.engine.Hash, st.job, st.pod)
	if err != nil {
		return nil, err
	}
	recAt, eventsAt, fetchesAt := len(readLines(h.rec)), len(readLines(h.events)), len(readLines(h.fetchLog))
	lookupsAt := h.gh.lookups.Load()
	fmt.Printf("S4T S10 STEP variant=%s step=%s item=%s run=%s attempt=%d job=%s pod=%s request_commit=%s tip_at_request=%s failing_engine=%v\n",
		variant, st.name, st.item, st.run, st.attempt, st.job, st.pod, requested, label(tip), st.fail)
	requests, writes := h.fake.mark()
	code, err := h.runBinary("build", "full", "--request", path)
	if err != nil {
		return nil, err
	}
	h.report(requests, writes)

	builds, heads, engineIDs := []string{}, []string{}, 0
	for _, line := range linesFrom(h.rec, recAt) {
		if line == "invocation engine-id" {
			engineIDs++
		}
		if f := strings.Fields(line); len(f) == 4 && f[0] == "target-build" {
			built := label(f[2])
			if f[1] != "build" {
				built = f[1] + ":" + built
			}
			builds, heads = append(builds, built), append(heads, label(f[3]))
		}
	}
	fetches := []string{}
	for _, line := range linesFrom(h.fetchLog, fetchesAt) {
		f := strings.Fields(line)
		if ref := f[len(f)-1]; ref == "refs/heads/main" {
			fetches = append(fetches, "main")
		} else {
			fetches = append(fetches, label(ref))
		}
	}
	engineAt, engineNS := -1, ""
	recordAt := map[string]int{}
	for i, line := range linesFrom(h.events, eventsAt) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		show := false
		switch {
		case f[0] == "engine":
			show = true
			if f[1] == "build" && engineAt < 0 {
				engineAt, engineNS = i, strings.TrimPrefix(f[len(f)-1], "ns=")
			}
		case f[0] == "store-write" && strings.HasSuffix(f[1], "/"+recordName):
			show = true
			bucket, _, _ := strings.Cut(f[1], "/")
			if _, seen := recordAt[bucket]; !seen {
				recordAt[bucket] = i
			}
		case f[0] == "store-write" && strings.HasSuffix(f[1], "/index.json"):
			show = true
		}
		if show {
			fmt.Printf("S4T S10 EVENT step=%s #%d %s\n", st.name, i, line)
		}
	}
	records := map[string]string{}
	for _, bucket := range []string{west, central} {
		obj, ok := h.fake.get(bucket, recordName)
		if !ok {
			records[bucket] = "absent"
			fmt.Printf("S4T S10 RECORD step=%s bucket=%s absent\n", st.name, bucket)
			continue
		}
		var target sourcetarget.Target
		if err := json.Unmarshal(obj.body, &target); err != nil {
			records[bucket] = "undecodable"
			fmt.Printf("S4T S10 RECORD step=%s bucket=%s undecodable\n", st.name, bucket)
			continue
		}
		records[bucket] = label(target.Commit)
		fmt.Printf("S4T S10 RECORD step=%s bucket=%s commit=%s branch=%s run_matches=%v repository_id=%d job=%s pod=%s object_gen=%d created=%s created_ns=%d\n",
			st.name, bucket, label(target.Commit), target.DefaultBranch, target.Run == st.run, target.RepositoryID, target.Job, target.PodUID,
			obj.generation, obj.created.Format(time.RFC3339Nano), obj.created.UnixNano())
	}
	type runResult struct {
		Outcome      string                                 `json:"outcome"`
		Reason       string                                 `json:"reason"`
		Generation   string                                 `json:"generation"`
		TargetCommit string                                 `json:"targetCommit"`
		Buckets      map[string]codegraphbases.BucketResult `json:"buckets"`
	}
	var result *runResult
	for _, bucket := range []string{west, central} {
		obj, ok := h.fake.get(bucket, resultName)
		if !ok {
			fmt.Printf("S4T S10 RESULT step=%s bucket=%s absent\n", st.name, bucket)
			continue
		}
		var r runResult
		if err := json.Unmarshal(obj.body, &r); err != nil {
			fmt.Printf("S4T S10 RESULT step=%s bucket=%s undecodable\n", st.name, bucket)
			continue
		}
		buckets, _ := json.Marshal(r.Buckets)
		fmt.Printf("S4T S10 RESULT step=%s bucket=%s outcome=%q target=%s generation=%s buckets=%s reason_b64=%s\n", st.name, bucket,
			r.Outcome, label(r.TargetCommit), r.Generation, buckets, base64.StdEncoding.EncodeToString([]byte(r.Reason)))
		if result == nil {
			result = &r
		}
	}
	target, outcome, skipped := "no-result", "no-result", false
	if result != nil {
		target, outcome = label(result.TargetCommit), result.Outcome
		skipped = result.Buckets["us-west1"].Result == "skipped" && result.Buckets["us-central1"].Result == "skipped"
	}
	indexes := map[string][]string{}
	for _, bucket := range []string{west, central} {
		obj, ok := h.fake.get(bucket, h.indexName())
		if !ok {
			indexes[bucket] = []string{"no-index"}
			continue
		}
		var index struct {
			Entries []struct {
				Commit string `json:"commit"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(obj.body, &index); err != nil {
			indexes[bucket] = []string{"undecodable"}
			continue
		}
		indexes[bucket] = []string{}
		for _, e := range index.Entries {
			indexes[bucket] = append(indexes[bucket], label(e.Commit))
		}
	}
	recordWrites := func() string {
		at := func(bucket string) string {
			if i, ok := recordAt[bucket]; ok {
				return "#" + strconv.Itoa(i)
			}
			return "none"
		}
		engine := "none"
		if engineAt >= 0 {
			engine = "#" + strconv.Itoa(engineAt)
		}
		return fmt.Sprintf("west=%s central=%s engine-build=%s", at(west), at(central), engine)
	}()
	fmt.Printf("S4T S10 FACTS variant=%s step=%s exit=%d outcome=%q target=%s builds=%s checkout_heads=%s engine_id_invocations=%d fetches=%s record_west=%s record_central=%s record_writes_and_engine_start=[%s] engine_build_ns=%s skipped=%v index_west=%s index_central=%s github_lookups=%d proxy_refused_total=%d\n",
		variant, st.name, code, outcome, target, listText(builds), listText(heads), engineIDs, listText(fetches), records[west], records[central],
		recordWrites, engineNS, skipped, listText(indexes[west]), listText(indexes[central]), h.gh.lookups.Load()-lookupsAt, h.gh.refused.Load())

	var checks []s10Check
	add := func(name, item, want, got string, ok bool) {
		checks = append(checks, s10Check{name: name, item: item, want: want, got: got, ok: ok})
	}
	exitWant := "0"
	if !st.want.exitZero {
		exitWant = "nonzero"
	}
	add("exit", st.item, exitWant, strconv.Itoa(code), (code == 0) == st.want.exitZero)
	add("engine-builds", st.item, listText(st.want.builds), listText(builds), slices.Equal(builds, st.want.builds))
	if st.want.heads != nil {
		add("checkout-head-at-build", st.item, listText(st.want.heads), listText(heads), slices.Equal(heads, st.want.heads))
	}
	add("fetches", st.item, listText(st.want.fetches), listText(fetches), slices.Equal(fetches, st.want.fetches))
	add("record-west", st.item, st.want.record, records[west], records[west] == st.want.record)
	add("record-central", st.item, st.want.record, records[central], records[central] == st.want.record)
	_, westWritten := recordAt[west]
	_, centralWritten := recordAt[central]
	if st.want.recordWrites {
		ok := westWritten && centralWritten && (engineAt < 0 || (recordAt[west] < engineAt && recordAt[central] < engineAt))
		add("record-created-before-build", st.item, "both buckets, before any engine build", recordWrites, ok)
	} else {
		add("record-not-rewritten", st.item, "no record write", recordWrites, !westWritten && !centralWritten)
	}
	add("skipped", st.item, strconv.FormatBool(st.want.skipped), strconv.FormatBool(skipped), skipped == st.want.skipped)
	add("index-west", st.item, listText(st.want.index), listText(indexes[west]), slices.Equal(indexes[west], st.want.index))
	add("index-central", st.item, listText(st.want.index), listText(indexes[central]), slices.Equal(indexes[central], st.want.index))
	add("target-commit", "d", st.want.target, target, target == st.want.target)
	var failed []string
	for _, c := range checks {
		fmt.Printf("S4T S10 CHECK variant=%s step=%s item=%s check=%s ok=%v want=%s got=%s\n", variant, st.name, c.item, c.name, c.ok, c.want, c.got)
		if !c.ok {
			failed = append(failed, c.name)
		}
	}
	verdict := "PASS"
	if len(failed) != 0 {
		verdict = "FAIL"
	}
	fmt.Printf("S4T S10 VERDICT variant=%s step=%s item=%s verdict=%s failed=%s\n", variant, st.name, st.item, verdict, listText(failed))
	return checks, nil
}

// targetScenario is surface 10. Steps, in one harness process (one fake store):
//
//	a     run A attempt 1: main at T1; builds T1, records T1 in both buckets before the build.
//	c     run C attempt 1: main still at T1, which run A's entry names: skipped, no build.
//	      main moves to T2.
//	b1    run A attempt 2: uses run A's record T1, not the tip T2 (skipped: A's entry names T1).
//	b2-1  run B attempt 1: records the tip T2; its engine build fails.
//	      main moves to T3.
//	b2-2  run B attempt 2: builds the recorded T2, not the tip T3.
//
// supplied=false sends no commit (ruling 213's direct route). supplied=true sends the tip at
// request time, as a scheduler before ruling 213 did: the head records it before the build and
// refuses a later attempt whose commit differs from the record.
func (h *harness) targetScenario(supplied bool) error {
	variant := "empty-commit"
	if supplied {
		variant = "supplied-commit"
	}
	h.markTest(west, central)
	if err := h.initIndex(west, central); err != nil {
		return err
	}
	if _, err := gitRun(h.origin, "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		return err
	}
	if err := h.installGitWrapper(); err != nil {
		return err
	}
	if err := h.startGitHub(); err != nil {
		return err
	}
	if err := h.setEngine(engineParams{mode: "target", tree: "from-clone"}); err != nil {
		return err
	}
	labels := map[string]string{h.first: "C1", h.commit: "C2", h.latest: "T1"}
	label := func(sha string) string {
		if sha == "" {
			return "none"
		}
		if l, ok := labels[sha]; ok {
			return l
		}
		return "other:" + sha[:min(8, len(sha))]
	}
	fmt.Printf("S4T S10 FIXTURE variant=%s C1=%s C2=%s T1=%s main=T1\n", variant, h.first, h.commit, h.latest)
	commitFor := func(sha string) string {
		if supplied {
			return sha
		}
		return ""
	}
	const (
		runA = "00000000-0000-4000-8000-0000000000a1"
		runB = "00000000-0000-4000-8000-0000000000b1"
		runC = "00000000-0000-4000-8000-0000000000c1"
	)
	pod := func(n int) string { return fmt.Sprintf("5a16a63c-aea1-4da0-92ae-1beaaeda7a%02d", n) }
	var all []s10Check
	step := func(st s10Step) error {
		checks, err := h.targetStep(variant, st, label)
		if err != nil {
			return fmt.Errorf("step %s: %w", st.name, err)
		}
		all = append(all, checks...)
		return nil
	}

	a := s10Step{name: "a", item: "a", run: runA, job: "example-s10a", pod: pod(1), attempt: 1, sequence: 1, commit: commitFor(h.latest),
		want: s10Want{exitZero: true, builds: []string{"T1"}, heads: []string{"T1"}, fetches: []string{"main"}, target: "T1", record: "T1", recordWrites: true, index: []string{"T1"}}}
	c := s10Step{name: "c", item: "c", run: runC, job: "example-s10c", pod: pod(2), attempt: 1, sequence: 2, commit: commitFor(h.latest),
		want: s10Want{exitZero: true, builds: []string{}, fetches: []string{"main"}, target: "T1", record: "T1", recordWrites: true, skipped: true, index: []string{"T1"}}}
	if supplied {
		a.want.fetches, c.want.fetches = []string{"T1"}, []string{"T1"}
	}
	if err := step(a); err != nil {
		return err
	}
	if err := step(c); err != nil {
		return err
	}

	t2, err := h.advanceMain("moved once\n")
	if err != nil {
		return err
	}
	labels[t2] = "T2"
	fmt.Printf("S4T S10 MOVE main T1 -> T2=%s\n", t2)
	b1 := s10Step{name: "b1", item: "b", run: runA, job: "example-s10a", pod: pod(3), attempt: 2, sequence: 1, commit: commitFor(t2),
		want: s10Want{exitZero: true, builds: []string{}, fetches: []string{"T1"}, target: "T1", record: "T1", skipped: true, index: []string{"T1"}}}
	b21 := s10Step{name: "b2-1", item: "b", run: runB, job: "example-s10b", pod: pod(4), attempt: 1, sequence: 3, commit: commitFor(t2), fail: true,
		want: s10Want{exitZero: false, builds: []string{"T2"}, heads: []string{"T2"}, fetches: []string{"main"}, target: "T2", record: "T2", recordWrites: true, index: []string{"T1"}}}
	if supplied {
		b1.want = s10Want{exitZero: false, builds: []string{}, fetches: []string{}, target: "T1", record: "T1", index: []string{"T1"}}
		b21.want.fetches = []string{"T2"}
	}
	if err := step(b1); err != nil {
		return err
	}
	if err := step(b21); err != nil {
		return err
	}

	t3, err := h.advanceMain("moved twice\n")
	if err != nil {
		return err
	}
	labels[t3] = "T3"
	fmt.Printf("S4T S10 MOVE main T2 -> T3=%s\n", t3)
	b22 := s10Step{name: "b2-2", item: "b", run: runB, job: "example-s10b", pod: pod(5), attempt: 2, sequence: 3, commit: commitFor(t3),
		want: s10Want{exitZero: true, builds: []string{"T2"}, heads: []string{"T2"}, fetches: []string{"T2"}, target: "T2", record: "T2", index: []string{"T1", "T2"}}}
	if supplied {
		b22.want = s10Want{exitZero: false, builds: []string{}, fetches: []string{}, target: "T2", record: "T2", index: []string{"T1"}}
	}
	if err := step(b22); err != nil {
		return err
	}

	for _, item := range []string{"a", "b", "c", "d"} {
		verdict, failed := "PASS", []string{}
		for _, check := range all {
			if check.item == item && !check.ok {
				verdict = "FAIL"
				failed = append(failed, check.name)
			}
		}
		fmt.Printf("S4T S10 ITEM variant=%s item=%s verdict=%s failed_checks=%d\n", variant, item, verdict, len(failed))
	}
	return nil
}
