package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAnUnmarkedVerificationRunCountsAsAnyRun(t *testing.T) {
	for _, row := range []struct {
		name  string
		apps  []string
		fails []string
	}{
		{"unset", nil, []string{verificationName}},
		{"configured", []string{windowApp}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps(row.apps))
			run := verificationObservation(3, "completed", "failure", "2026-11-22T00:08:00Z", foreignApp)
			if err := h.s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			stored, _ := recordRunsStored(t, h.s)
			if got := SummaryOf(stored, len(row.apps) != 0).Failed; got.Count != len(row.fails) || !slices.Equal(got.Checks, row.fails) {
				t.Fatalf("failed checks = %+v, want %v", got, row.fails)
			}
		})
	}
}

func TestConfiguredReadersIgnoreVerificationStoredWithoutAnAppList(t *testing.T) {
	for _, tc := range []struct {
		name, status, conclusion string
	}{
		{"running", "in_progress", ""},
		{"failed", "completed", "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			fake := verifyFake()
			unset := openStore(t, conn, WithClock(stampsOn(t, fake)))
			ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
			foreign := verificationObservation(2, tc.status, tc.conclusion, "2026-11-22T00:06:00Z", foreignApp)
			h := &windowHead{s: unset, z: testSummarizer(unset, 0), pub: &recPub{}, fake: fake}
			h.observe(t, ciOK)
			unsetWriter := dispatchWriter(t, conn)
			ciOnly, err := unsetWriter.ReadHeadFromLeader(ciOK.Owner, ciOK.Repo, ciOK.Number, ciOK.SHA)
			if err != nil || !ciOnly.Found {
				t.Fatalf("read the ordinary CI snapshot: found=%t, err=%v", ciOnly.Found, err)
			}
			h.observe(t, foreign)
			stored, _ := recordRunsStored(t, unset)
			ordinary := SummaryOf(stored, false)
			if ordinary.Failed.Count+ordinary.Running.Count != 1 {
				t.Fatalf("unset reader did not count the foreign run as ordinary CI: %+v", ordinary)
			}
			h.pass()
			if (h.pub.count() == 1) != (tc.status == "completed") {
				t.Fatalf("unset listener published %d times for a %s check", h.pub.count(), tc.status)
			}
			unset.StopWatch()

			configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerificationApps([]string{windowApp}))
			if err := configured.RearmMarkReads(t.Context()); err != nil {
				t.Fatal(err)
			}
			writer := dispatchWriter(t, conn, WithWriterVerificationApps([]string{windowApp}))
			read, err := writer.ReadHeadFromLeader(ciOK.Owner, ciOK.Repo, ciOK.Number, ciOK.SHA)
			if err != nil || !read.Found {
				t.Fatalf("read the configured snapshot: found=%t, err=%v", read.Found, err)
			}
			if read.Snapshot() != ciOnly.Snapshot() {
				t.Error("configured snapshot includes a foreign run stored while unset")
			}
			if read.WaitsOnAnEnd() {
				t.Error("configured writer waits for a foreign run stored while unset")
			}
			h = &windowHead{s: configured, z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("configured listener published %d settlements, want one without the foreign run", h.pub.count())
			}
			got := h.settlement(t)
			if got.Snapshot != ciOnly.state.Hash() || !slices.Equal(got.Passed.Checks, []string{"ci-ok"}) ||
				got.Failed.Count != 0 || got.Running.Count != 0 || len(got.FailingChecks) != 0 ||
				len(got.CheckRuns) != 1 || len(got.CheckRunsByApp) != 0 || len(got.VerificationUpdates) != 0 {
				t.Errorf("configured settlement includes the foreign run: %+v", got)
			}
			after, _ := recordRunsStored(t, configured)
			if after.Checks[verificationName] != stored.Checks[verificationName] {
				t.Fatal("configuration discarded the run needed by an unset reader")
			}
			h.pass()
			if h.pub.count() != 1 {
				t.Fatal("the same configuration settled twice")
			}
		})
	}
}

func TestAllowedVerificationReplacingAForeignPrimaryKeepsTheVerifiedSnapshot(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	unset := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(2, "completed", "failure", "2026-11-22T00:06:00Z", foreignApp)
	for _, run := range []contracts.CIObservation{ciOK, foreign} {
		if err := unset.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	unset.StopWatch()

	apps := []string{windowApp}
	configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerify(true), WithVerificationApps(apps))
	writer := dispatchWriter(t, conn, WithWriterVerificationApps(apps))
	h := &windowHead{s: configured, writer: writer, z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
	h.pass()
	h.answer(t, asked(t, h.z), ciOK, foreign)
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("setup published %d settlements, want one verified settlement", h.pub.count())
	}
	before, _ := recordRunsStored(t, configured)
	if !before.SettledEmitted || before.SettledHash == "" {
		t.Fatal("setup did not retain a verified snapshot")
	}

	h.observe(t, verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp))
	after, _ := recordRunsStored(t, configured)
	if after.SettledHash != before.SettledHash {
		t.Fatalf("allowed replacement cleared the verified snapshot: %q -> %q", before.SettledHash, after.SettledHash)
	}
	if primary := after.Checks[verificationName]; primary.CheckRunID != 3 || !primary.Verification {
		t.Fatalf("allowed replacement did not become the marked primary: %+v", primary)
	}
	if old := after.ChecksByApp[verificationName][foreignApp]; old.CheckRunID != 2 || old.Conclusion != "failure" {
		t.Fatalf("allowed replacement forgot the rollback result: %+v", old)
	}
	h.pass()
	if h.pub.count() != 2 {
		t.Fatalf("allowed replacement published %d settlements in total, want two", h.pub.count())
	}
	if revision, held := heldRequest(t, configured); held {
		t.Fatalf("allowed replacement requested verification again at revision %d", revision)
	}
	got := h.settlement(t)
	if got.Snapshot != before.SettledHash || got.Failed.Count != 0 || len(got.CheckRunsByApp) != 0 ||
		!slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}) {
		t.Fatalf("replacement settlement changed CI or exposed the foreign run: %+v", got)
	}
}

func TestConfiguredSummaryPromotesAnAllowedRunBehindAForeignPrimary(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	unset := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ciOK := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	foreign := verificationObservation(9, "in_progress", "", "2026-11-22T00:06:00Z", foreignApp)
	for _, run := range []contracts.CIObservation{ciOK, foreign} {
		if err := unset.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	unset.StopWatch()

	apps := []string{windowApp}
	configured := openStore(t, conn, WithClock(stampsOn(t, fake)), WithVerificationApps(apps))
	allowed := verificationObservation(3, "completed", "failure", "2026-11-22T00:07:00Z", windowApp)
	if err := configured.Record(t.Context(), allowed); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool {
		return st.ChecksByApp[verificationName][windowApp].CheckRunID == 3
	}, configured)
	stored, _ := recordRunsStored(t, configured)
	if primary, secondary := stored.Checks[verificationName], stored.ChecksByApp[verificationName][windowApp]; primary.CheckRunID != 9 || secondary.CheckRunID != 3 || !secondary.Verification {
		t.Fatalf("test requires the foreign primary and the allowed marked copy: primary=%+v, secondary=%+v", primary, secondary)
	}
	rollback := SummaryOf(stored, false)
	if len(rollback.VerificationApps) != 0 || rollback.Running.Count != 1 {
		t.Fatalf("unset summary did not retain the ordinary foreign run without an App list: %+v", rollback)
	}
	state := stored.WithVerificationApps(apps)
	if !state.VerificationMarked() {
		t.Error("direct reader did not select the allowed marked copy")
	}
	assertSummary := func(label string, got Summary) {
		t.Helper()
		want := CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}
		if !slices.Contains(got.CheckRuns, want) || len(got.CheckRuns) != 2 || len(got.CheckRunsByApp) != 0 {
			t.Errorf("%s did not name the allowed run as the primary: %+v", label, got)
		}
		if got.Failed.Count != 0 || got.Running.Count != 0 || !slices.Equal(got.Passed.Checks, []string{"ci-ok"}) {
			t.Errorf("%s put verification into a CI group: %+v", label, got)
		}
		if !slices.Equal(got.VerificationApps, apps) {
			t.Errorf("%s App list = %v, want %v", label, got.VerificationApps, apps)
		}
	}
	assertSummary("direct summary", SummaryOf(state, true))
	h := &windowHead{s: configured, z: testSummarizer(configured, 0), pub: &recPub{}, fake: fake}
	h.pass()
	if h.pub.count() != 1 {
		t.Fatalf("listener published %d settlements, want one", h.pub.count())
	}
	assertSummary("published settlement", h.settlement(t))
}
