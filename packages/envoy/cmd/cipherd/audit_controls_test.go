package main

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type auditControlDeclaration struct {
	check      string
	fail, pass []string
	seed       string
}

// auditSeedFaultObserved is the control-only property a seeded run records PASS only when
// its own evidence shows the seeded fault was injected and reached the code under test.
const auditSeedFaultObserved = "seed-fault-observed"

// problem names what keeps the row from declaring one verdict for each property it names.
// A patch fails at least one property. A seed passes auditSeedFaultObserved and names at
// least one other property: with must-fail properties it is an assertion-fail seed, and
// with none a handled fault whose other must-pass properties are the head's handling.
func (d auditControlDeclaration) problem() string {
	named := slices.Concat(d.fail, d.pass)
	slices.Sort(named)
	switch {
	case slices.Contains(named, ""):
		return "an empty property name"
	case len(slices.Compact(named)) != len(d.fail)+len(d.pass):
		return "a property declared more than once"
	case slices.Contains(d.fail, auditSeedFaultObserved):
		return auditSeedFaultObserved + " declared must fail"
	case d.seed == "" && len(d.fail) == 0:
		return "a patch with no must-fail property"
	case d.seed == "" && slices.Contains(d.pass, auditSeedFaultObserved):
		return "a patch that declares " + auditSeedFaultObserved
	case d.seed != "" && !slices.Contains(d.pass, auditSeedFaultObserved):
		return "a seed without must pass " + auditSeedFaultObserved
	case d.seed != "" && len(d.fail)+len(d.pass) == 1:
		return "a seed that judges no property beyond its injection"
	}
	return ""
}

// This is the closed inventory of delivered controls. No undeclared patch or
// placeholder row can satisfy a runtime check, and each row declares the verdict of
// every property it names (problem).
var requiredAuditControls = map[string]auditControlDeclaration{
	"maintenance-hold-old-boot-lock.patch":             {check: "c-maintenance-prerequisite", fail: []string{"old-boot-during-index", "old-boot-lock-observations"}},
	"maintenance-serving-boot-builds-concurrent.patch": {check: "c-maintenance-prerequisite", fail: []string{"serving-boot-skips-concurrent"}},
	"maintenance-record-before-concurrent-build.patch": {check: "c-maintenance-prerequisite", fail: []string{"failed-concurrent-unrecorded"}},
	"maintenance-work-pool-hook.patch":                 {check: "c-maintenance-prerequisite", fail: []string{"work-pool-capacity-auth"}},
	"maintenance-work-pool-fallback.patch":             {check: "c-maintenance-prerequisite", fail: []string{"work-pool-capacity-auth"}},
	"maintenance-test-page-bound-ordinary.patch":       {check: "c-maintenance-prerequisite", fail: []string{"test-page-bound-ordinary-refused"}, pass: []string{"test-page-bound-cluster-refused", "test-page-bound-store-refused"}},
	"maintenance-test-page-bound-cluster.patch":        {check: "c-maintenance-prerequisite", fail: []string{"test-page-bound-cluster-refused"}, pass: []string{"test-page-bound-ordinary-refused", "test-page-bound-store-refused"}},
	"maintenance-test-page-bound-store.patch":          {check: "c-maintenance-prerequisite", fail: []string{"test-page-bound-store-refused"}, pass: []string{"test-page-bound-ordinary-refused", "test-page-bound-cluster-refused"}},
	"maintenance-work-pool-token-reuse.patch":          {check: "c-maintenance-prerequisite", fail: []string{"work-pool-token-redial"}},
	"maintenance-proceed-without-class.patch":          {check: "c-maintenance-prerequisite", fail: []string{"migration-runner-exclusion"}},
	"maintenance-blocking-runner-hold.patch":           {check: "c-maintenance-prerequisite", fail: []string{"migration-runner-idle"}},
	"maintenance-return-uncertain-backend.patch":       {check: "c-maintenance-prerequisite", fail: []string{"migration-runner-backend-disposal"}},
	"maintenance-closed-set-boot-without-key.patch":    {check: "c-maintenance-prerequisite", fail: []string{"closed-set-boot-lock"}},
	"maintenance-closed-set-without-recheck.patch":     {check: "c-maintenance-prerequisite", fail: []string{"closed-set-recheck"}},
	"maintenance-explicit-without-mixed-key.patch":     {check: "c-maintenance-prerequisite", fail: []string{"closed-set-builder-exclusion"}},
	"maintenance-mixed-key-unrelated-build.patch":      {check: "c-maintenance-prerequisite", fail: []string{"old-boot-progress-unrelated-build"}},
	"maintenance-blocking-mixed-hold.patch":            {check: "c-maintenance-prerequisite", fail: []string{"closed-set-idle-retry"}},
	"maintenance-boot-keeps-mixed-key.patch":           {check: "c-maintenance-prerequisite", fail: []string{"closed-set-boot-release"}},
	"maintenance-serving-boot-always-loads.patch":      {check: "c-maintenance-prerequisite", fail: []string{"closed-set-boot-release"}},
	"maintenance-serving-boot-never-loads.patch":       {check: "c-maintenance-prerequisite", fail: []string{"closed-set-boot-lock"}},
	"maintenance-mixed-before-runner-class.patch":      {check: "c-maintenance-prerequisite", fail: []string{"runner-lock-order"}},
	"maintenance-mixed-key-uncertain-unlock.patch":     {check: "c-maintenance-prerequisite", fail: []string{"migration-runner-backend-disposal"}},
	"registry-change-serving-key.patch":                {check: "c-ci-multiprocess", fail: []string{"cross-release-lock-exclusion"}},
	"registry-blocking-try-hold.patch":                 {check: "c-ci-multiprocess", fail: []string{"advisory-try-hold-bounded"}},
	"writer-enrollment-insert.patch":                   {check: "c-one-writer", fail: []string{"source-one-writer"}, pass: []string{"decision-atomic", "release-no-value-session", "release-no-value-airlock"}},
	"writer-decision-pool.patch":                       {check: "c-one-writer", fail: []string{"decision-atomic"}, pass: []string{"source-one-writer", "release-no-value-session", "release-no-value-airlock"}},
	"writer-ignore-release-commit.patch":               {check: "c-one-writer", fail: []string{"release-no-value-session", "release-no-value-airlock"}, pass: []string{"source-one-writer", "decision-atomic"}},
	"writer-variant-extra-key.patch":                   {check: "c-one-writer", fail: []string{"writer-compatibility"}},
	"writer-unlisted-shape.patch":                      {check: "c-one-writer", fail: []string{"writer-catalog"}},
	"writer-missing-held-case.seed":                    {check: "c-one-writer", fail: []string{"writer-compatibility"}, pass: []string{"seed-fault-observed"}, seed: "writer-missing-held-case"},
	"judged-applied-key.patch":                         {check: "c-judged-type", fail: []string{"judged-consumers"}},
	"judged-false-string.patch":                        {check: "c-judged-type", fail: []string{"judged-applied-types"}},
	"redaction-request-reason.patch":                   {check: "c-caller-text", fail: []string{"redaction-request-reason", "redaction-log-lines"}, pass: []string{"redaction-release-values"}},
	"redaction-legacy-raw.patch":                       {check: "c-caller-text", fail: []string{"redaction-legacy-raw"}},
	"redaction-rewrite-authority.patch":                {check: "c-caller-text", fail: []string{"authority-unchanged"}},
	"facts-pool-read.patch":                            {check: "c-frozen-facts", fail: []string{"facts-at-append"}},
	"facts-legacy-empty.patch":                         {check: "c-frozen-facts", fail: []string{"facts-legacy-null"}},
	"facts-direct-clock.patch":                         {check: "c-frozen-facts", fail: []string{"xid-before-clock"}},
	"backfill-omit-redaction.patch":                    {check: "c-legacy-backfill", fail: []string{"backfill-redaction"}},
	"backfill-overwrite-winner.patch":                  {check: "c-legacy-backfill", fail: []string{"backfill-winner"}},
	"backfill-null-as-empty.patch":                     {check: "c-legacy-backfill", fail: []string{"backfill-null-eligibility"}},
	"backfill-null-xid-only.patch":                     {check: "c-legacy-backfill", fail: []string{"backfill-rollout-row"}},
	"backfill-cursor-complete.patch":                   {check: "c-legacy-backfill", fail: []string{"backfill-completion"}},
	"backfill-ignore-signals.patch":                    {check: "c-legacy-backfill", fail: []string{"backfill-cancel"}},
	"backfill-page-end-after-bytecut.patch":            {check: "c-legacy-backfill", fail: []string{"backfill-byte-cut-single-walk"}},
	"backfill-id-only-generationtie.patch":             {check: "c-legacy-backfill", fail: []string{"backfill-generation-tie-single-walk"}},
	"backfill-restricted-insert.seed":                  {check: "c-legacy-backfill", fail: []string{"backfill-authority"}, pass: []string{"seed-fault-observed"}, seed: "backfill-restricted-insert"},
	"backfill-deferred-commit.seed":                    {check: "c-legacy-backfill", pass: []string{"backfill-batch-atomicity", "seed-fault-observed"}, seed: "backfill-deferred-commit"},

	"generation-plain-snapshot.patch":              {check: "c-generation-lock", fail: []string{"rr-stale-snapshot"}},
	"generation-cached-generation.patch":           {check: "c-generation-lock", fail: []string{"rc-rotation-race"}},
	"partition-missing-statement-protection.patch": {check: "c-keep-rows", fail: []string{"every-partition-refuses"}},
	"partition-reset-sequence.patch":               {check: "c-keep-rows", fail: []string{"sequence-progress"}},
	"partition-missing-parent-key.seed":            {check: "c-keep-rows", fail: []string{"partition-parent-key"}, pass: []string{"seed-fault-observed"}, seed: "partition-missing-parent-key"},
	"partition-missing-secondary-index.seed":       {check: "c-keep-rows", fail: []string{"partition-secondary-index"}, pass: []string{"seed-fault-observed"}, seed: "partition-missing-secondary-index"},
	"architecture-uncovered-notes.seed":            {check: "c-component-file", fail: []string{"coverage"}, pass: []string{"validity", "parse", "seed-fault-observed"}, seed: "architecture-uncovered-notes"},
	"architecture-invalid-front-matter.seed":       {check: "c-component-file", fail: []string{"validity", "parse"}, pass: []string{"seed-fault-observed"}, seed: "architecture-invalid-front-matter"},

	"export-no-generation-cursor.patch":              {check: "c-export-fence", fail: []string{"once-across-histories"}},
	"export-sealed-destination-horizon.patch":        {check: "c-export-fence", fail: []string{"sealed-drain"}},
	"export-highest-committed-fence.patch":           {check: "c-export-fence", fail: []string{"held-xid-not-skipped"}},
	"export-random-index-names.patch":                {check: "c-export-fence", fail: []string{"replay-reconciles"}},
	"export-skip-rotation-diagnostics.patch":         {check: "c-export-fence", fail: []string{"skipped-rotation-diagnostic"}},
	"export-lag-eligible-only.patch":                 {check: "c-export-fence", fail: []string{"lag-includes-held"}},
	"export-stale-writer-generation.patch":           {check: "c-export-fence", fail: []string{"rc-rotation-race"}},
	"export-source-transaction-eleven-seconds.patch": {check: "c-export-fence", fail: []string{"source-xact-within-premise"}},
	"export-source-transaction-xid.patch":            {check: "c-export-fence", fail: []string{"source-xact-no-xid"}},
	"export-run-never-ends.patch":                    {check: "c-export-fence", fail: []string{"source-xact-within-premise"}},
	"export-run-bytes-differ.patch":                  {check: "c-export-fence", fail: []string{"run-bytes-identical"}},
	"export-no-page-bound.patch":                     {check: "c-export-fence", fail: []string{"backlog-drain"}},
	"export-page-bound-plus-one.patch":               {check: "c-export-fence", fail: []string{"page-bound-holds"}},
	"export-page-connection-before-place.patch":      {check: "c-export-fence", fail: []string{"page-bound-before-connection"}},
	"export-page-refusal-differs.patch":              {check: "c-export-fence", fail: []string{"page-bound-refusal"}},
	"export-wrong-generation.seed":                   {check: "c-export-fence", pass: []string{"adopt-validates-identity", "seed-fault-observed"}, seed: "export-wrong-generation"},
	"export-wrong-start.seed":                        {check: "c-export-fence", pass: []string{"adopt-validates-identity", "seed-fault-observed"}, seed: "export-wrong-start"},
	"export-missing-local-row.seed":                  {check: "c-export-fence", pass: []string{"coverage-validation", "seed-fault-observed"}, seed: "export-missing-local-row"},
	"export-restored-cursor.seed":                    {check: "c-export-fence", pass: []string{"replay-reconciles", "seed-fault-observed"}, seed: "export-restored-cursor"},

	"export-large-advance-first-fragment.patch":     {check: "c-export-large", fail: []string{"no-partial-progress"}},
	"export-large-early-manifest.patch":             {check: "c-export-large", fail: []string{"manifest-last"}},
	"export-large-truncate-projection.patch":        {check: "c-export-large", fail: []string{"complete-content"}},
	"export-large-fragments-as-rows.patch":          {check: "c-export-large", fail: []string{"one-logical-row"}},
	"export-large-fragment-local-redaction.patch":   {check: "c-export-large", fail: []string{"sentinel-across-cuts"}},
	"export-large-positional-existence-only.patch":  {check: "c-export-large", fail: []string{"positional-conflict"}},
	"export-large-move-error-as-eof.patch":          {check: "c-export-large", fail: []string{"source-error-not-eof"}},
	"export-large-post-rewind-error-as-eof.patch":   {check: "c-export-large", fail: []string{"source-error-not-eof"}},
	"export-large-header-error-as-eof.patch":        {check: "c-export-large", fail: []string{"source-error-not-eof"}},
	"export-large-run-fetch-error-as-eof.patch":     {check: "c-export-large", fail: []string{"source-error-not-eof"}},
	"export-large-confirmed-match-rewind.patch":     {check: "c-export-large", fail: []string{"confirmed-match-no-rewind"}},
	"export-large-verifier-read-error-as-eof.patch": {check: "c-export-large", fail: []string{"verifier-error-not-eof"}},
	"export-large-referenced-fragment.seed":         {check: "c-export-large", pass: []string{"witness-refused", "seed-fault-observed"}, seed: "export-large-referenced-fragment"},
	"export-large-source-error.seed":                {check: "c-export-large", pass: []string{"source-error-not-eof", "seed-fault-observed"}, seed: "export-large-source-error"},
	"export-large-replay-error-matrix.seed":         {check: "c-export-large", pass: []string{"source-error-not-eof", "seed-fault-observed"}, seed: "export-large-replay-error-matrix"},

	"export-large-fill-cap-plus-one.patch":          {check: "c-export-large", fail: []string{"fill-cap"}},
	"export-large-stop-removed.patch":               {check: "c-export-large", fail: []string{"source-xact-within-premise"}},
	"export-large-overrun-no-line.patch":            {check: "c-export-large", fail: []string{"premise-exceeded-reported"}},
	"export-large-overrun-no-counter.patch":         {check: "c-export-large", fail: []string{"premise-exceeded-reported"}},
	"export-large-overrun-completing-count.patch":   {check: "c-export-large", fail: []string{"premise-exceeded-reported"}},
	"export-large-overrun-no-completing-line.patch": {check: "c-export-large", fail: []string{"premise-exceeded-reported"}},

	"resources-whole-native.patch":            {check: "c-reader-resources", fail: []string{"native-piece-bound"}},
	"resources-bounded-accumulation.patch":    {check: "c-reader-resources", fail: []string{"rss-delta"}, pass: []string{"native-piece-bound"}},
	"resources-advance-source-error.patch":    {check: "c-reader-resources", fail: []string{"source-error-no-progress"}},
	"resources-no-scroll.patch":               {check: "c-reader-resources", fail: []string{"rewind-same-portal"}},
	"resources-reselect-on-replay.patch":      {check: "c-reader-resources", fail: []string{"one-selection-per-row"}},
	"resources-close-each-window.patch":       {check: "c-reader-resources", fail: []string{"one-selection-per-row"}},
	"resources-run-replay-reselect.patch":     {check: "c-reader-resources", fail: []string{"one-selection-per-row"}},
	"resources-run-stored-size.patch":         {check: "c-reader-resources", fail: []string{"rss-delta"}, pass: []string{"native-piece-bound"}},
	"resources-absolute-off-by-one.patch":     {check: "c-reader-resources", fail: []string{"continuity-check"}},
	"resources-held-source-output.patch":      {check: "c-reader-resources", fail: []string{"no-source-during-output"}},
	"resources-text-hex-row.patch":            {check: "c-reader-resources", fail: []string{"native-piece-bound"}, pass: []string{"rss-delta"}},
	"resources-return-uncertain.patch":        {check: "c-reader-resources", fail: []string{"uncertain-connection-discarded"}},
	"resources-cancel-without-rollback.patch": {check: "c-reader-resources", fail: []string{"uncertain-connection-discarded"}},
	"resources-omit-idle-bound.patch":         {check: "c-reader-resources", fail: []string{"idle-orphan-bounded"}},
	"resources-backfill-join.patch":           {check: "c-reader-resources", fail: []string{"archive-v1-immutable"}},
	"resources-header-count.seed":             {check: "c-reader-resources", fail: []string{"continuity-check"}, pass: []string{"seed-fault-observed"}, seed: "resources-header-count"},
	"resources-replay-bytes.seed":             {check: "c-reader-resources", fail: []string{"replay-reference-bytes"}, pass: []string{"seed-fault-observed"}, seed: "resources-replay-bytes"},
	"resources-deep-malformed.seed":           {check: "c-reader-resources", pass: []string{"deep-malformed-refused", "seed-fault-observed"}, seed: "resources-deep-malformed"},
}

func TestEveryRequiredAuditControlIsDeclared(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "..", "scripts", "testdata", "audit-mutants", "*.patch"))
	if err != nil {
		t.Fatal(err)
	}
	seeds, err := filepath.Glob(filepath.Join("..", "..", "scripts", "testdata", "audit-seeds", "*.seed"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, seeds...)
	seen := map[string]bool{}
	for _, path := range files {
		name := filepath.Base(path)
		want, ok := requiredAuditControls[name]
		if !ok {
			t.Errorf("unexpected control %s", name)
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		var checks, fail, pass, seed []string
		diff := false
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "# check: "):
				checks = append(checks, strings.TrimPrefix(line, "# check: "))
			case strings.HasPrefix(line, "# must fail: "):
				fail = append(fail, strings.TrimPrefix(line, "# must fail: "))
			case strings.HasPrefix(line, "# must pass: "):
				pass = append(pass, strings.TrimPrefix(line, "# must pass: "))
			case strings.HasPrefix(line, "# seed: "):
				seed = append(seed, strings.TrimPrefix(line, "# seed: "))
			case strings.HasPrefix(line, "--- a/packages/envoy/"):
				diff = true
			}
		}
		if err := scanner.Err(); err != nil {
			t.Error(err)
		}
		file.Close()
		kindMatches := strings.HasSuffix(name, ".patch") && want.seed == "" && len(seed) == 0 && diff ||
			strings.HasSuffix(name, ".seed") && want.seed != "" && slices.Equal(seed, []string{want.seed}) && !diff
		if len(checks) != 1 || checks[0] != want.check || !slices.Equal(fail, want.fail) || !slices.Equal(pass, want.pass) || !kindMatches {
			t.Errorf("%s: check=%v must_fail=%v must_pass=%v seed=%v real_diff=%t; want %s/%v/%v/%s", name, checks, fail, pass, seed, diff, want.check, want.fail, want.pass, want.seed)
		}
		seen[name] = true
	}
	for name, want := range requiredAuditControls {
		if !seen[name] {
			t.Errorf("missing required causal control %s", name)
		}
		if problem := want.problem(); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
	}
}
