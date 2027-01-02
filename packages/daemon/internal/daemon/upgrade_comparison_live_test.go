package daemon

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"io"
	"os/exec"
)

const upgradeStores, upgradeRows = "busyrole", "10|10b|10c|10d"

const upgradeOldCommit = "ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1"

func TestUpgradeComparison(t *testing.T) {
	second := os.Getenv("RT_SECOND_ROOT")
	if second == "" {
		t.Skip("no second tree: run it with legion-remote-test --second-ref")
	}
	run := func(dir string, env []string, name string, args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), name, args...)
		command.Dir, command.Env = dir, append(os.Environ(), env...)
		began := time.Now()
		out, err := command.CombinedOutput()
		t.Logf("HALF %s %.200s in %s: %v", name, strings.Join(args, " "), time.Since(began).Round(time.Millisecond), err)
		for line := range strings.Lines(string(out)) {
			if strings.HasPrefix(line, "OLD ") {
				t.Log(strings.TrimSpace(line))
			}
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out[max(0, len(out)-20000):])
		}
		return strings.TrimSpace(string(out))
	}
	if head := run(second, nil, "git", "-c", "safe.directory=*", "-C", second, "rev-parse", "HEAD"); head != upgradeOldCommit {
		t.Fatalf("the second tree is at %s, want %s", head, upgradeOldCommit)
	}
	scratch := t.TempDir()
	packed, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(upgradeOldHalf)))
	if err != nil {
		t.Fatal(err)
	}
	half, err := io.ReadAll(packed)
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(second, "packages", "daemon")
	rig := filepath.Join(module, "internal", "daemon", "outbox_scratch_dispatch_test.go")
	content, err := os.ReadFile(rig)
	if err != nil {
		t.Fatal(err)
	}
	edited := string(content)
	for _, edit := range [][2]string{{"fmt.Sprintf(`msg=\"dispatch: listening\" addr=127.0.0.1:%d`, d.port)", "fmt.Sprintf(\"127.0.0.1:%d\", d.port)"},
		{"bus = \"NATS_URLS=\" + d.natsURL\n", "bus = \"NATS_URLS=\" + d.natsURL\n\t\tcommand.Env = append(command.Env, \"ENVOY_MACHINE_ID=dispatch-local\")\n"}} {
		if strings.Count(edited, edit[0]) != 1 {
			t.Fatalf("the old rig holds %d times %q, want once", strings.Count(edited, edit[0]), edit[0])
		}
		edited = strings.Replace(edited, edit[0], edit[1], 1)
	}
	replace := map[string]string{filepath.Join(module, "internal", "daemon", "zz_upgrade_leave_test.go"): filepath.Join(scratch, "leave.go"), rig: filepath.Join(scratch, "rig.go")}
	for path, text := range map[string]string{filepath.Join(scratch, "leave.go"): string(half), filepath.Join(scratch, "rig.go"): edited} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile, binary, out := filepath.Join(scratch, "overlay.json"), filepath.Join(scratch, "old.test"), filepath.Join(scratch, "left")
	if err := errors.Join(os.WriteFile(overlayFile, overlay, 0o600), os.Mkdir(out, 0o700)); err != nil {
		t.Fatal(err)
	}
	modules := t.TempDir()
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", modules).Run() })
	own := []string{"CGO_ENABLED=0", "GOMODCACHE=" + modules, "GOPROXY=" + os.Getenv("GOPROXY") + ",https://proxy.golang.org", "GOSUMDB=off", "GOFLAGS=-mod=readonly"}
	run(module, own, "go", "test", "-vet=off", "-c", "-overlay", overlayFile, "-o", binary, "./internal/daemon")
	built, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("HALF the old test binary of %s: sha256 %x", upgradeOldCommit, sha256.Sum256(built))
	dispatchBinary, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), os.Getenv("LEGION_TEST_BUILD_DISPATCH"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPGRADE_OUT", out)
	run(filepath.Join(module, "internal", "daemon"), []string{"UPGRADE_DISPATCH=" + dispatchBinary}, binary, "-test.v", "-test.count=1", "-test.timeout", "30m", "-test.run", "^TestUpgradeLeave$/^("+upgradeStores+")$")
	for store := range strings.SplitSeq(upgradeStores, "|") {
		if _, err := os.Stat(filepath.Join(out, store+".json")); err != nil {
			t.Fatalf("the old half left no store %s: %v", store, err)
		}
	}
	takeAfterTheUpgrade(t, strings.Split(upgradeRows, "|"))
}

type upgradeFacts struct {
	Project, Issue, Title, Role, Token, Session string
	Artifact                                    string
	Number                                      int
	Tokens                                      []string
	Live                                        []liveWorker
	State, Attempt                              string
	Generation                                  uint64
	Process                                     bool
	Old                                         upgradeMessage
}

type upgradeMessage struct {
	ID, Text, Where                                  string
	Delivered, Confirmed, Prompted, ReachedOldWorker bool
}

type liveWorker struct {
	Token, Role, Tree, Session, Secret, BootToken, Model, SetModel string
	Open                                                           []string
	Counts                                                         map[string]uint64
	Read, OutsideForm                                              uint64
	Overflowed                                                     bool
}

const (
	otherProberModel    = "prober-model-two"
	secondWording       = "Probe the second wording of this plan, and nothing else."
	takeLiveTurnLasts   = 6 * time.Second
	takeTaskTurnLasts   = 2 * time.Second
	takeOnceOnlyWatch   = 40 * time.Second
	takeReportArrives   = 45 * time.Second
	takeNativeWatch     = 40 * time.Second
	takeTextAfterTurn   = 30 * time.Second
	takeOldTextArrives  = 45 * time.Second
	takeOwnTurnCounted  = 15 * time.Second
	takeArchitectServed = 30 * time.Second
)

type takeRow struct {
	timed                bool
	fileType, servedType string
	name, store          string
	strip, queued        bool
	fileModel            string
	silent               bool
	watch                time.Duration
	run                  func(*takeRun)
}

type takeLaunch struct {
	method, session, secret, wait, outcome string
	spec                                   runtime.SpawnSpec
	seen                                   time.Duration
	c                                      *stepClaimant
}

type takePrompt struct {
	at                                    time.Duration
	token, session, boot, class, delivery string
	attempt, binding                      string
	launch                                uint64
	live                                  bool
}

type takeTurn struct {
	c      *stepClaimant
	due    time.Time
	prompt int
	live   bool
}

type takeLive struct {
	token, session, boot, cut string
	began, ended              time.Duration
	served                    bool
}

type takeAnswer struct {
	at                 time.Duration
	route, class, text string
	accepted           bool
}

type takeEntry struct {
	at                     time.Duration
	level, msg, err, claim string
}

type takeRun struct {
	t         *testing.T
	id        string
	row       takeRow
	facts     upgradeFacts
	r         *ownerStepsRig
	client    *dispatch.HTTPClient
	booted    time.Time
	contract  int
	callsRead int
	launches  []*takeLaunch
	processes map[claim.Token]string
	gone      map[string]bool
	turns     map[claim.Token]*takeTurn
	live      *takeLive
	prompts   []takePrompt
	answers   []takeAnswer
	others    map[claim.Role]int
	lastEnd   time.Duration
	oldEnd    time.Duration
	holding   bool
	lines     int
	original  string
	failed    []string
	unproven  []string
	known     []string
	rig       bool
	own       bool
	finished  bool
	settled   bool
	frozen    bool
	soon      bool
	soonText  string
}

func takeAfterTheUpgrade(t *testing.T, wanted []string) {
	for _, row := range []takeRow{
		{name: "1 built-in role, old launch resumed, reports", store: "builtin", watch: 45 * time.Second, run: takeOld},
		{name: "2 built-in role, no model recorded, reports", store: "builtin", strip: true, watch: 45 * time.Second, run: takeOld},
		{name: "3 plan role, old launch resumed, reports", store: "role", watch: 45 * time.Second, run: takeOld},
		{name: "4 plan role, ends with no report, then the plan is given again", store: "role", silent: true, run: func(k *takeRun) {
			k.originalStage()
			k.trial()
		}},
		{name: "5 plan role with its file in the repository, ends with no report", store: "role", fileModel: planProberModel, silent: true, run: (*takeRun).originalStage},
		{name: "6 built-in role resumed before its task came, reports", store: "early", watch: 75 * time.Second, run: takeEither},
		{name: "7 worker in a turn, unsent old message, same role and model, reports", store: "busy", watch: 180 * time.Second, run: takeKept},
		{name: "8 worker in a turn, unsent old message, no model recorded, reports", store: "busy", strip: true, watch: 180 * time.Second, run: takeKept},
		{name: "9 worker in a turn, unsent old message, its role now names another model, reports", store: "busyrole", fileModel: otherProberModel, watch: 180 * time.Second, run: takeFresh(otherProberModel)},
		{name: "10 worker in a turn, unsent old message, plan role with its file, reports", timed: true, store: "busyrole", fileModel: planProberModel, watch: 180 * time.Second, run: takeKept},
		{name: "10b as 10, the role file now says another type, reports", store: "busyrole", fileModel: planProberModel, fileType: "review", watch: 180 * time.Second, run: takeNotKept},
		{name: "10c as 10, the served run says no type, reports", store: "busyrole", fileModel: planProberModel, servedType: "none", watch: 180 * time.Second, run: takeFresh(planProberModel)},
		{name: "10d as 10, the served run says another type, reports", store: "busyrole", fileModel: planProberModel, servedType: "review", watch: 180 * time.Second, run: takeFresh(planProberModel)},
		{name: "11 no process, no model recorded, old message delivered and never confirmed, role file, reports", store: "role", strip: true, queued: true, fileModel: planProberModel, watch: 180 * time.Second, run: takeFresh(planProberModel)},
		{name: "12 worker in a turn, unsent old message, plan role with no file, reports", store: "busyrole", watch: 180 * time.Second, run: takeKept},
		{name: "14 plan role with its file, old launch resumed, reports, as row 3", store: "role", fileModel: planProberModel, watch: 45 * time.Second, run: takeOld},
	} {
		id, _, _ := strings.Cut(row.name, " ")
		var k *takeRun
		if !slices.Contains(wanted, id) {
			continue
		}
		t.Run(id, func(t *testing.T) {
			k = &takeRun{soonText: "no text came, or the row stopped before this check",
				t: t, id: id, row: row, processes: map[claim.Token]string{}, gone: map[string]bool{}, turns: map[claim.Token]*takeTurn{}, others: map[claim.Role]int{}}
			defer k.verdict()
			k.note("SCENARIO %s", row.name)
			k.boot()
			k.connectLive()
			row.run(k)
			k.finish()
		})
		if row.timed {
			t.Run(id+"-diagnostic-text-soon-after-the-turn", func(t *testing.T) {
				result := "GREEN"
				if k == nil || !k.soon {
					result = "RED"
					t.Fail()
				}
				if k != nil {
					k.note("DIAGNOSTIC text-soon-after-the-turn %s, apart from the row's verdict: %s", result, k.soonText)
				}
			})
		}
	}
}

func takeOld(k *takeRun) {
	k.observe()
	starts, texts := k.starts(), k.texts()
	k.check("one-resume-of-the-old-launch", len(starts) == 1 && starts[0].method == "Resume" && starts[0].session == k.facts.Session &&
		starts[0].spec.Claim == claim.Token(k.facts.Token) && starts[0].outcome == "served", "%s", k.startsText())
	k.check("saved-old-text-once", len(texts) == 1 && texts[0].class == "old" && k.kept(texts[0]) && k.target(texts[0]),
		"%s, want the saved message %s once in %s", k.textsText(), k.facts.Old.ID, k.facts.Session)
	k.checkReport()
}

func takeEither(k *takeRun) {
	k.observe()
	texts := k.texts()
	k.check("one-text-of-the-target", len(texts) == 1 && k.target(texts[0]) && texts[0].at <= k.row.watch,
		"%s, want the message %s or the brief of attempt %s, once, within %s of the boot", k.textsText(), k.facts.Old.ID, k.facts.Attempt, k.row.watch)
	k.checkReport()
	if starts := k.starts(); len(starts) > 1 {
		k.note("FINDING to read: %d processes of the checking role for one task: %s", len(starts), k.startsText())
	}
	k.note("NOTE %s", k.startsText())
	for _, p := range texts {
		k.note("NOTE the %s text came to the old claim's kept session %t: %s in %s", p.class, k.kept(p), p.token, p.session)
	}
}

func takeKept(k *takeRun) {
	k.observe()
	live := k.checkLiveTurn()
	starts, texts := k.starts(), k.texts()
	k.check("one-text-in-the-kept-session", len(texts) == 1 && k.kept(texts[0]), "%s, want one in %s", k.textsText(), k.facts.Session)
	if len(texts) > 0 {
		late := texts[0].at - live.ended
		k.check("text-of-the-target", k.target(texts[0]), "%s, want the message %s or the brief of attempt %s", k.textsText(), k.facts.Old.ID, k.facts.Attempt)
		k.check("text-not-before-the-turn-ended", live.ended > 0 && late >= 0, "it came %s after the turn ended, want 0s or more", tenths(late))
		k.soon = live.ended > 0 && late >= 0 && late <= takeTextAfterTurn
		k.soonText = fmt.Sprintf("it came %s after the turn ended, want 0s to %s", tenths(late), takeTextAfterTurn)
	}
	k.check("no-needless-start", len(starts) == 0 || len(starts) == 1 && starts[0].method == "Resume" && starts[0].session == k.facts.Session &&
		live.ended > 0 && starts[0].seen >= live.ended && k.contract != api.DaemonAPIVersion(),
		"%s; the turn ended at +%s; the old process speaks plugin contract %d and the daemon %d; want no start, or one Resume of the kept session after the turn for that difference",
		k.startsText(), tenths(live.ended), k.contract, api.DaemonAPIVersion())
	k.checkReport()
	if len(texts) == 0 {
		k.identities("when no text came")
	}
	if k.row.store != "busyrole" {
		return
	}
	switch refused := k.refusals(0); {
	case len(refused) > 0 && k.row.fileModel == "":
		k.known = append(k.known, "native-start")
		k.note("KNOWN native-start: RED, the import fault this row expects, apart from the old message above: %s", entriesText(refused))
	case len(refused) > 0:
		k.check("native-start-not-refused", false, "the role's file is served, and the daemon could still not build a start: %s", entriesText(refused))
	default:
		k.note("NOTE native-start: no refusal was logged here. That does not show that the daemon can build a start of the task.")
	}
}

func takeNotKept(k *takeRun) {
	k.observe()
	k.checkLiveTurn()
	texts := k.texts()
	k.check("no-text-in-the-kept-session", !slices.ContainsFunc(texts, k.kept), "%s; want none in %s", k.textsText(), k.facts.Session)
	k.note("NOTE what started instead: %s; %s; %s", k.startsText(), k.textsText(), k.answersText())
	k.note("NOTE Dispatch's attempt %s holds a report %t; log: %s", k.facts.Attempt, k.reported(k.facts.Attempt), entriesText(k.refusals(0)))
}

func takeFresh(model string) func(*takeRun) {
	return func(k *takeRun) {
		k.observe()
		after := time.Duration(0)
		if k.facts.Process {
			after = k.checkLiveTurn().ended
		}
		starts, texts := k.starts(), k.texts()
		if len(starts) == 2 && starts[0].method == "Resume" && starts[0].session == k.facts.Session && starts[0].seen >= after && k.contract != api.DaemonAPIVersion() &&
			!slices.ContainsFunc(texts, func(p takePrompt) bool { return p.boot == starts[0].spec.BootToken }) {
			k.note("FINDING to read: the daemon first resumed the kept session, for plugin contract %d and not %d, and gave it no text: %s", k.contract, api.DaemonAPIVersion(), starts[0])
			starts = starts[1:]
		}
		k.check("one-start-in-a-new-session", len(starts) == 1 && starts[0].method == "Spawn" && starts[0].spec.ResumeSessionFile == "" && starts[0].seen >= after,
			"%s, want one Spawn, not before +%s", k.startsText(), tenths(after))
		k.check("one-text-of-the-target", len(texts) == 1 && k.target(texts[0]),
			"%s, want the message %s or the brief of attempt %s, once", k.textsText(), k.facts.Old.ID, k.facts.Attempt)
		if len(texts) > 0 {
			p, serving := texts[0], "no start of this boot"
			ok := false
			for _, l := range starts {
				if l.spec.BootToken == p.boot {
					serving = l.String()
					ok = l.method == "Spawn" && l.session == p.session && p.session != k.facts.Session && string(l.spec.Claim) == p.token && l.spec.Model == model
				}
			}
			k.check("text-to-that-session-on-the-model", ok, "the text came to %s in %s, served by %s, want a new session on %q", p.token, p.session, serving, model)
		} else {
			k.identities("when no text came")
		}
		k.checkReport()
	}
}

func (k *takeRun) originalStage() {
	k.until(takeOldTextArrives, func() bool { return len(k.texts()) > 0 })
	k.until(takeOldTextArrives, func() bool { return len(k.texts()) == 0 || k.oldEnd > 0 && !k.checking() })
	old := slices.IndexFunc(k.prompts, func(p takePrompt) bool { return p.class == "old" })
	k.check("saved-old-text", old >= 0 && k.kept(k.prompts[old]) && k.target(k.prompts[old]) && k.oldEnd > 0,
		"%s; the unreported turn ended at +%s; want the saved message %s in %s", k.textsText(), tenths(k.oldEnd), k.facts.Old.ID, k.facts.Session)
	found := k.until(takeNativeWatch, func() bool {
		_, _, own := k.ownLaunch(0)
		return own
	})
	k.until(10*time.Second, func() bool { return !k.checking() })
	p, row, _ := k.ownLaunch(0)
	refused := k.refusals(0)
	switch {
	case found:
		k.original = "GREEN"
		k.check("own-launch", true, "the converted task's own launch gave %s the %s text at +%s, as delivery %s: %s", p.session, p.class, tenths(p.at), p.delivery, row)
		if p.at < k.oldEnd {
			k.note("NOTE the task's own launch began at +%s, beside the old turn that ended at +%s", tenths(p.at), tenths(k.oldEnd))
		}
		k.check("own-launch-reports", slices.ContainsFunc(k.answers, func(a takeAnswer) bool { return a.route == "dispatch" && a.accepted }), "%s", k.answersText())
		k.checkReported(p.attempt)
		k.check("no-undefined-role", len(refused) == 0, "the daemon also said that the role is undefined: %s", entriesText(refused))
	case len(refused) > 0:
		k.original = "RED"
		k.check("own-launch", false, "the daemon could not build the converted task's own launch: %s", entriesText(refused))
	default:
		k.original = "NOT PROVEN"
		k.cannotSay("own-launch", "no launch of the converted task and no refusal of one came in %s after the unreported turn ended at +%s; %s; the daemon can hold the task for a reason it does not log, or start it later than this row watches",
			takeNativeWatch, tenths(k.oldEnd), k.startsText())
	}
	k.identities("at the end of the original stage")
	k.settle()
	k.frozen, k.finished = true, true
	k.note("ORIGINAL STAGE %s, failed %q, not proven %q. Nothing after this line changes it.", k.original, k.failed, k.unproven)
}

func (k *takeRun) trial() {
	imported, err := store.ReadTaskWorkflowImport(context.Background(), k.r.st.Pool(), k.r.key)
	switch {
	case k.original == "GREEN":
		k.note("TRIAL NOT RUN: the original stage already started the converted task, so a register would show nothing about it")
		return
	case k.oldEnd == 0 || k.checking():
		k.note("TRIAL NOT RUN: the unreported turn of the old message did not settle")
		return
	case err != nil || !imported.Imported:
		k.note("TRIAL NOT RUN: the original import is sealed %t, %v", imported.Imported, err)
		return
	}
	if k.giveAgain("v1", 1) {
		k.note("TRIAL v2 NOT RUN: a start of the converted task came in v1")
		return
	}
	k.giveAgain("v2", 2)
}

func (k *takeRun) giveAgain(stage string, version int) bool {
	known := k.snapshot("before register " + stage)
	from, asked := len(k.prompts), k.since()
	if version == 2 {
		k.r.editPlan(k.facts.Artifact, map[string]any{"op": "replace", "find": deploymentTaskText, "with": secondWording}, 2)
		k.note("TRIAL %s: the plan's task text was replaced", stage)
	}
	status, body := k.registerAgain(version)
	answered := k.since()
	k.note("TRIAL %s: register_plan version %d, asked at +%s, was answered at +%s: %d %.700s", stage, version, tenths(asked), tenths(answered), status, body)
	k.snapshot("just after register " + stage)
	started := k.until(takeNativeWatch, func() bool {
		_, _, own := k.ownLaunch(from)
		return own
	})
	k.until(10*time.Second, func() bool { return !k.checking() })
	k.snapshot("at the end of " + stage)
	for _, p := range k.prompts[from:] {
		cause := "UNCERTAIN: this attempt stood before the register, so a retry of the daemon's own can have started it"
		switch {
		case p.class == "other":
			continue
		case strings.HasPrefix(p.class, "old"):
			cause = "the old message again, no start of the converted task's own"
		case p.at < answered:
			cause = "UNCERTAIN: it came before the register was answered"
		case p.class == "new-v2" && version == 2:
			cause = "after this register: only version 2 holds this text"
		case known == nil:
			cause = "UNCERTAIN: the attempts before the register could not be read"
		case !known[p.attempt]:
			cause = "after this register: this attempt did not stand before it"
		}
		k.note("TRIAL %s: %s text %s for attempt %q came to %s in %s at +%s. %s", stage, p.class, p.delivery, p.attempt, p.token, p.session, tenths(p.at), cause)
	}
	refused := k.refusals(asked)
	k.note("TRIAL %s RESULT: answered %d; a start of the converted task's own came %t; refused starts since the register: %s", stage, status, started, entriesText(refused))
	return started
}

func (k *takeRun) registerAgain(version int) (int, string) {
	stale := ""
	for {
		var c *stepClaimant
		if !k.until(takeArchitectServed, func() bool {
			c = nil
			for _, held := range k.r.claims {
				if held.role == claim.RoleArchitect {
					c = held
				}
			}
			return c != nil && c.bootToken != stale && !slices.ContainsFunc(k.launches, func(l *takeLaunch) bool { return l.spec.Claim == c.token && l.outcome == "" })
		}) {
			return 0, fmt.Sprintf("no architect's process stood served within %s, after a refusal of the old one %t", takeArchitectServed, stale != "")
		}
		status, body := k.registerInATurn(c, version)
		if stale != "" || status != http.StatusConflict || !strings.Contains(body, "STALE_PLUGIN_CONTRACT") {
			return status, body
		}
		stale = c.bootToken
		k.note("TRIAL the architect's old process was refused for its plugin contract, so the call waits for the daemon's own launch of it: %.300s", body)
	}
}

func (k *takeRun) registerInATurn(c *stepClaimant, version int) (int, string) {
	k.holding = true
	defer func() { k.holding = false }()
	c.send(shimwire.AgentStart{})
	counted := k.until(takeOwnTurnCounted, func() bool {
		return k.working(c.token)
	})
	status, body := 0, "the daemon did not count the architect's own turn within "+takeOwnTurnCounted.String()
	if counted {
		var granted string
		if granted, status, body = k.grant(c); granted != "" {
			var answer []byte
			status, answer = k.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
				GrantID: granted, Issue: k.r.key, ArtifactID: k.facts.Artifact, Version: version}, false)
			body = string(answer)
		}
	}
	if k.r.claims[c.token] != c {
		return status, body + " (the daemon ended the architect's process in this turn)"
	}
	c.answer()
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.reportActivity(k.r.d, sh, claim.BackgroundWork{})
	c.send(shimwire.AgentEnd{})
	return status, body
}

func (k *takeRun) grant(c *stepClaimant) (string, int, string) {
	status, body := k.r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.tree, Issue: c.issue}, false)
	var granted api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
		return "", status, fmt.Sprintf("the grant was refused: %.400s", body)
	}
	return granted.GrantID, status, ""
}

func (k *takeRun) boot() {
	t, row, ctx := k.t, k.row, context.Background()
	text, err := os.ReadFile(filepath.Join(os.Getenv("UPGRADE_OUT"), row.store+".json"))
	if err != nil {
		t.Fatalf("the old half left no state %s: %v", row.store, err)
	}
	if err := json.Unmarshal(text, &k.facts); err != nil {
		t.Fatal(err)
	}
	facts := k.facts
	if facts.Token == "" || facts.Session == "" || facts.Attempt == "" || facts.Old.ID == "" || facts.Old.Text == "" {
		t.Fatalf("the state %s names the claim %q, the session %q, the attempt %q and the message %q, want each", row.store, facts.Token, facts.Session, facts.Attempt, facts.Old.ID)
	}
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = copyDatabase(t, "upg_"+row.store+"_daemon")
	proof := newLiveProofWithConfig(t, cfg, true, false)
	proof.cfg.Project, proof.cfg.AdmissionCap, proof.cfg.Models = facts.Project, 8, []string{planProberModel, otherProberModel}
	proof.cfg.Projects = map[string]config.Project{facts.Project: {}}
	if proof.project, err = claim.ProjectToken(facts.Project); err != nil {
		t.Fatal(err)
	}
	pool := proof.st.Pool()
	k.sameAsLeft(pool)
	byHand := func(what, statement string) {
		tag, err := pool.Exec(ctx, statement, facts.Token)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v, want one", what, tag.RowsAffected(), err)
		}
		k.note("BY HAND %s on %s", what, facts.Token)
	}
	if row.strip {
		byHand("the recorded model removed", `update claims set session_run = session_run - 'workerModel' where token = $1 and session_run ? 'workerModel'`)
	}
	switch row.servedType {
	case "":
	case "none":
		byHand("the type removed from the ended run that the kept session served", `update step_starts set record = record - 'type' where claim = $1 and kind = 'step' and run = 'ended' and record->>'type' = 'testing'`)
	default:
		byHand("the type of the ended run that the kept session served set to "+row.servedType, `update step_starts set record = jsonb_set(record, '{type}', '"`+row.servedType+`"') where claim = $1 and kind = 'step' and run = 'ended' and record->>'type' = 'testing'`)
	}
	if row.queued {
		byHand("the claim set to queued", `update claims set state = 'queued' where token = $1 and state = 'launching' and locator is null`)
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binary, _ := scratchDispatchClone(t, root)
	board := startScratchDispatchOn(t, scratchDispatchOptions{binary: binary, database: copyDatabase(t, "upg_"+row.store+"_dispatch")})
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.issues = []walkIssue{{key: facts.Issue, title: facts.Title, number: facts.Number}}
	r.on(facts.Issue)
	r.github.open("legion/"+r.key, r.number)
	if row.fileModel != "" {
		file := "---\ntype: " + cmp.Or(row.fileType, "testing") + "\nmodel: " + row.fileModel + "\n---\n" + planProberPrompt + "\n"
		servingRoleFile(planProber, func() string { return file })(r)
	}
	for _, held := range facts.Tokens {
		writePrompt(t, r.cfg, claim.Token(held))
	}
	r.boot()
	k.r, k.booted = r, time.Now()
	signed := r.cfg
	signed.DispatchTokenFile = ""
	k.client = typedPlanDispatchClient(t, signed)
	k.contract = r.d.claim(claim.Token(facts.Token)).PluginContract
}

func (k *takeRun) sameAsLeft(pool *store.Pool) {
	facts := k.facts
	same := func(what string, got []string, want ...string) {
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			k.t.Fatalf("%s of the copied database reads %q, and the old half left %q", what, got, want)
		}
	}
	same("the claim", textRows(k.t, pool, `select token || ' ' || state || ' ' || session || ' ' || generation || ' process ' || (locator is not null) from claims where token = $1`, facts.Token),
		fmt.Sprintf("%s %s %s %d process %t", facts.Token, facts.State, facts.Session, facts.Generation, facts.Process))
	var live []string
	for _, worker := range facts.Live {
		live = append(live, worker.Token)
	}
	same("the processes", textRows(k.t, pool, `select token from claims where locator is not null`), live...)
	same("the open run", textRows(k.t, pool, `select coalesce(record->>'id', '') from step_starts where issue = $1 and role = $2 and run = 'open'`, facts.Issue, facts.Role), facts.Attempt)
	message := `select delivery_id from pending_task_deliveries where claim_token = $1 and task = $2 and confirmed_at is null`
	whose := facts.Token
	if facts.Old.Where == "outbox" {
		message = `select 'outbox:' || id from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1 and payload->>'task' = $2`
		whose = facts.Role
	}
	same("the old message", textRows(k.t, pool, message, whose, facts.Old.Text), facts.Old.ID)
	k.note("LEFT %s %s in %s at generation %d, process %t; message %s in %s for attempt %s: delivered %t, confirmed %t, received by the old worker %t", facts.Token, facts.State, facts.Session,
		facts.Generation, facts.Process, facts.Old.ID, facts.Old.Where, facts.Attempt, facts.Old.Delivered, facts.Old.Confirmed, facts.Old.ReachedOldWorker)
}

func (k *takeRun) connectLive() {
	r := k.r
	for _, held := range k.facts.Live {
		token := claim.Token(held.Token)
		c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: r.key, tree: held.Tree, role: claim.Role(held.Role), session: held.Session,
			secret: held.Secret, model: held.Model, setModel: held.SetModel, bootToken: held.BootToken, prompts: make(chan shimwire.Prompt, 8),
			open: held.Open, inTurn: len(held.Open) > 0, counts: held.Counts, read: held.Read, outsideForm: held.OutsideForm, overflowed: held.Overflowed}
		stored, found, err := r.st.ReadClaim(context.Background(), token)
		if err != nil || !found {
			k.t.Fatalf("read the claim of the live worker %s: found %t, %v", token, found, err)
		}
		if err := k.connect(c); err != nil {
			k.readCalls()
			if held.Token != k.facts.Token && slices.ContainsFunc(k.launches, func(l *takeLaunch) bool { return l.spec.Claim == token }) {
				k.note("LIVE %s was launched again before its old process connected: %v", token, err)
				continue
			}
			k.t.Fatal(c.refusedHello(err))
		}
		if stored.Locator != nil {
			k.processes[token] = stored.Locator.Incarnation
		}
		k.say("LIVE %s connected again in %s, in a turn %t, after %d reads of its model totals", token, c.session, c.inTurn, held.Read)
		if !c.inTurn {
			continue
		}
		if held.Token != k.facts.Token {
			k.t.Fatalf("the live worker %s is in a turn, and only %s can be", token, k.facts.Token)
		}
		due := k.booted.Add(takeLiveTurnLasts)
		if soonest := time.Now().Add(takeLiveTurnLasts / 2); due.Before(soonest) {
			due = soonest
		}
		k.turns[token] = &takeTurn{c: c, due: due, prompt: -1, live: true}
		k.live = &takeLive{token: held.Token, session: held.Session, boot: held.BootToken, began: k.since()}
	}
}

func (k *takeRun) connect(c *stepClaimant) error {
	r := k.r
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	sh, err := ackedHello(k.t, address, countingHello(c.bootToken))
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sh = sh
	c.mu.Unlock()
	r.claims[c.token] = c
	d := r.d
	sh.serve(func() { c.serve(sh, d) })
	return nil
}

func (k *takeRun) until(limit time.Duration, done func() bool) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		k.readCalls()
		k.serveLaunches()
		for _, token := range slices.Sorted(maps.Keys(k.r.claims)) {
			k.readPrompts(k.r.claims[token])
		}
		k.endTurns()
		if done() {
			return true
		}
	}
	return false
}

func (k *takeRun) observe() {
	if k.until(k.row.watch-k.since(), func() bool { return len(k.texts()) > 0 }) {
		k.until(2*takeOnceOnlyWatch, func() bool { return !k.checking() && k.lastEnd > 0 && k.since()-k.lastEnd > takeOnceOnlyWatch })
	}
}

func (k *takeRun) readCalls() {
	calls := k.r.rt.Calls()
	for _, call := range calls[k.callsRead:] {
		switch call.Method {
		case "Spawn", "Resume":
			l := &takeLaunch{method: call.Method, spec: call.Spec, seen: k.since(), session: strings.TrimSuffix(filepath.Base(call.Spec.ResumeSessionFile), ".jsonl")}
			if call.Spec.ResumeSessionFile == "" {
				l.session = k.r.newSession("fresh")
			}
			k.launches = append(k.launches, l)
			k.say("START %s", l)
		case "Stop":
			k.ended(call.Method, call.Locator.Claim, call.Locator.Incarnation)
		case "Release":
			process := ""
			if call.Released.Locator != nil {
				process = call.Released.Locator.Incarnation
			}
			k.ended(call.Method, call.Released.Claim, process)
		}
	}
	k.callsRead = len(calls)
}

func (k *takeRun) ended(method string, token claim.Token, process string) {
	k.say("%s of %s, process %q", method, token, process)
	if k.live != nil && string(token) == k.live.token && k.live.ended == 0 && k.live.cut == "" && process != k.processes[token] {
		k.live.cut = fmt.Sprintf("the daemon's %s naming process %q while its turn ran", method, process)
	}
	if k.gone[string(token)+" "+process] {
		return
	}
	if process != "" && k.processes[token] == process {
		k.drop(token, "the daemon's "+method+" of its process")
		return
	}
	for _, l := range k.launches {
		if l.spec.Claim == token && l.outcome == "" && (l.c != nil || process == "") {
			l.outcome = "ended by the daemon's " + method + " before it was ready"
			k.drop(token, l.outcome)
		}
	}
}

func (k *takeRun) drop(token claim.Token, why string) {
	c := k.r.claims[token]
	if c == nil {
		return
	}
	if unread := len(c.prompts); unread > 0 {
		k.note("NOTE %d prompts of %s in %s were not read before its end: %s", unread, token, c.session, why)
	}
	if turn := k.turns[token]; turn != nil {
		k.note("NOTE an open turn of %s in %s was cut: %s", token, c.session, why)
		if turn.live {
			k.live.cut, k.live.ended = why, k.since()
		}
		delete(k.turns, token)
	}
	if process := k.processes[token]; process != "" {
		k.gone[string(token)+" "+process] = true
	}
	c.closeConn()
	delete(k.r.claims, token)
	delete(k.processes, token)
}

func (k *takeRun) serveLaunches() {
	for i, l := range k.launches {
		if l.outcome != "" {
			continue
		}
		if slices.ContainsFunc(k.launches[i+1:], func(later *takeLaunch) bool {
			return later.spec.Claim == l.spec.Claim && later.spec.Generation > l.spec.Generation
		}) {
			l.outcome = "superseded"
			if l.c != nil && k.r.claims[l.spec.Claim] == l.c {
				k.drop(l.spec.Claim, "a later generation superseded it")
			}
			continue
		}
		wait := k.serve(l)
		if wait == "" {
			l.outcome = "served"
			k.say("SERVED %s", l)
		} else if wait != l.wait {
			k.say("WAIT %s: %s", l, wait)
		}
		l.wait = wait
	}
}

func (k *takeRun) serve(l *takeLaunch) string {
	r, spec := k.r, l.spec
	if l.secret == "" {
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: spec.BootToken, SessionID: l.session, OmpSessionFile: sessionFile(l.session), AgentID: l.session, PluginContract: api.DaemonAPIVersion(),
		}, false)
		var registered claim.RegisterResponse
		if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Secret == "" {
			return fmt.Sprintf("its registration is answered %d %.300s", status, body)
		}
		l.secret = registered.Secret
	}
	if l.c == nil {
		k.drop(spec.Claim, fmt.Sprintf("generation %d replaced it", spec.Generation))
		model := cmp.Or(spec.Model, stepRecordsModel)
		c := &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: r.key, tree: spec.Tree, role: claim.Role(spec.Role), session: l.session, secret: l.secret,
			model: model, setModel: model, bootToken: spec.BootToken, prompts: make(chan shimwire.Prompt, 8)}
		if err := k.connect(c); err != nil {
			return "its hello is refused: " + err.Error()
		}
		l.c = c
	}
	stored, found, err := r.st.ReadClaim(context.Background(), spec.Claim)
	if err != nil || !found || stored.Locator == nil || stored.Generation != spec.Generation {
		return fmt.Sprintf("the store holds no process of it: found %t, generation %d, %v", found, stored.Generation, err)
	}
	seen, err := r.rt.Probe(context.Background(), *stored.Locator)
	if err != nil || seen.Kind != runtime.Alive {
		return fmt.Sprintf("the runtime reads its process %q, %v", seen.Kind, err)
	}
	k.processes[spec.Claim] = stored.Locator.Incarnation
	if status, body := l.c.requestReady(spec.Generation); status != http.StatusNoContent {
		return fmt.Sprintf("its ready is answered %d %.300s", status, body)
	}
	return ""
}

func (k *takeRun) readPrompts(c *stepClaimant) {
	for c != nil && !(k.holding && c.role == claim.RoleArchitect) {
		select {
		case prompt := <-c.prompts:
			k.take(c, prompt)
		default:
			return
		}
	}
}

func (k *takeRun) take(c *stepClaimant, prompt shimwire.Prompt) {
	turn, index := k.turns[c.token], -1
	if c.role == claim.Role(k.facts.Role) {
		class, difference := k.classify(prompt.Message)
		p := takePrompt{at: k.since(), token: string(c.token), session: c.session, boot: c.bootToken, class: class, delivery: prompt.DeliveryID, live: turn != nil && turn.live}
		if _, tail, named := strings.Cut(prompt.Message, "Task report identity: "); named {
			var identity struct {
				Run       string `json:"run"`
				Launch    uint64 `json:"launch"`
				BindingID string `json:"binding_id"`
			}
			if err := json.NewDecoder(strings.NewReader(tail)).Decode(&identity); err != nil {
				k.note("NOTE the report identity of %s is unread: %v", prompt.DeliveryID, err)
			}
			p.attempt, p.launch, p.binding = identity.Run, identity.Launch, identity.BindingID
		}
		adopted := textRows(k.t, k.r.st.Pool(), `select coalesce(task_launch->>'attempt', '') || ' launch ' || coalesce(task_launch->>'launch', '') from pending_task_deliveries
			where claim_token = $1 and delivery_id = $2 and task_launch is not null`, string(c.token), prompt.DeliveryID)
		k.prompts = append(k.prompts, p)
		index = len(k.prompts) - 1
		k.note("PROMPT %d to %s in %s as %s, in a turn %t: class %s, attempt %q launch %d binding %q; stored for attempt %q: %.260q", index+1, p.token, p.session, p.delivery, turn != nil,
			p.class, p.attempt, p.launch, p.binding, adopted, prompt.Message)
		if difference != "" {
			k.note("PROMPT %d %s", index+1, difference)
		}
	} else {
		k.others[c.role]++
		k.say("OTHER message to the %s, not counted: %.100q", c.role, prompt.Message)
	}
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	switch {
	case turn == nil:
		k.turns[c.token] = &takeTurn{c: c, due: time.Now().Add(takeTaskTurnLasts), prompt: index}
	case !turn.live && index >= 0 && k.prompts[index].class != "other" && (turn.prompt < 0 || k.prompts[turn.prompt].class == "other"):
		turn.prompt, turn.due = index, time.Now().Add(takeTaskTurnLasts)
	}
}

func (k *takeRun) classify(text string) (class, difference string) {
	body := k.facts.Old.Text
	if strings.HasPrefix(body, "Working copy: ") {
		_, body, _ = strings.Cut(body, "\n")
	}
	body = strings.TrimSpace(body)
	whole, native := strings.Contains(text, body), strings.Contains(text, "Work on task ")
	switch at := strings.Index(text, body[:min(len(body), 60)]); {
	case whole && native:
		return "mixed", ""
	case whole:
		return "old", ""
	case native && strings.Contains(text, secondWording):
		return "new-v2", ""
	case native && strings.Contains(text, deploymentTaskText):
		return "new-v1", ""
	case native:
		return "new-other", ""
	case at >= 0:
		sent, i := text[at:], 0
		for i < len(body) && i < len(sent) && body[i] == sent[i] {
			i++
		}
		return "old-rewritten", fmt.Sprintf("leaves the saved old text at byte %d: saved %.160q, sent %.160q", i, body[i:], sent[i:])
	}
	return "other", ""
}

func (k *takeRun) endTurns() {
	for _, token := range slices.Sorted(maps.Keys(k.turns)) {
		turn := k.turns[token]
		if time.Now().Before(turn.due) {
			continue
		}
		k.readCalls()
		k.readPrompts(k.r.claims[token])
		if k.turns[token] != turn || time.Now().Before(turn.due) {
			continue
		}
		checking := turn.c.role == claim.Role(k.facts.Role)
		if turn.live {
			k.live.served, k.live.ended = k.working(token), k.since()
		}
		old := false
		if turn.prompt >= 0 && k.prompts[turn.prompt].class != "other" {
			p := k.prompts[turn.prompt]
			old = strings.HasPrefix(p.class, "old")
			if old && k.row.silent {
				k.note("UNREPORTED the turn of %s in %s on %s ends with no report", p.token, p.session, p.delivery)
			} else {
				k.reportRun(turn.c, p)
			}
		}
		delete(k.turns, token)
		turn.c.endTurn()
		if checking {
			k.lastEnd = k.since()
			if old && k.oldEnd == 0 {
				k.oldEnd = k.lastEnd
			}
		}
		k.say("END of the turn of %s in %s", token, turn.c.session)
	}
}

func (k *takeRun) reportRun(c *stepClaimant, p takePrompt) {
	answer := takeAnswer{class: p.class, route: "daemon"}
	before := p.attempt
	if before == "" {
		before = k.facts.Attempt
	}
	if k.reported(before) {
		k.check("not-reported-before", false, "Dispatch's attempt %s already held a report when the agent of %s gave its own", before, p.delivery)
	}
	said, tester := "", k.facts.Role == string(claim.RoleTester)
	if tester {
		said = handoffReport(k.r.key, c.session, "test")
	}
	if strings.HasPrefix(p.class, "new-") {
		answer.route = "dispatch"
		submission := report.Submission{Launch: p.launch, BindingID: p.binding, Facts: report.Facts{Summary: "the probes pass", Verdict: "pass", Commit: stepRecordsHead, Body: said}}
		answer.route = "dispatch"
		status, body := k.submitWithKeyOf("ses_stranger_"+strings.ToLower(k.id), p.attempt, submission)
		k.check("a-strangers-key-is-refused", status == http.StatusForbidden && !k.reported(p.attempt), "%d %.300s; the attempt holds a report %t", status, body, k.reported(p.attempt))
		status, body = k.submitWithKeyOf(c.session, p.attempt, submission)
		var receipt report.Receipt
		err := json.Unmarshal(body, &receipt)
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("%d %.300s", status, body)
		}
		answer.accepted = err == nil && receipt.Status == report.Accepted && receipt.ForLaunch(k.r.key, p.attempt, p.launch, c.session)
		k.note("OWN KEY the report of %s went with the key of its own session %s: status %d", c.token, c.session, status)
		answer.text = fmt.Sprintf("receipt %q for run %q launch %d in %q, %v", receipt.ID, receipt.Run, receipt.Launch, receipt.Session, err)
	} else {
		k.identities("just before the report of " + p.delivery)
		granted, status, refused := k.grant(c)
		answer.text = fmt.Sprintf("%d %s", status, refused)
		if granted != "" {
			req := api.HandoffCompleteRequest{GrantID: granted, Summary: "the probes pass", Verdict: "pass", Commit: stepRecordsHead}
			if tester {
				req.Report = said
			}
			status, body := k.r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
			answer.accepted, answer.text = status == http.StatusOK, fmt.Sprintf("%d %.500s", status, body)
		}
	}
	answer.at = k.since()
	k.answers = append(k.answers, answer)
	k.note("REPORT of %s in %s on %s by the %s route: accepted %t: %s", c.token, c.session, p.delivery, answer.route, answer.accepted, answer.text)
	if !answer.accepted {
		k.identities("just after the refused report of " + p.delivery)
	}
}

func (k *takeRun) submitWithKeyOf(session, attempt string, submission report.Submission) (int, []byte) {
	k.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		k.t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, k.r.cfg.Project, false, keyThumbprint(k.t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(k.t, client, k.r.dispatch.base, http.MethodPut, "/api/v2/issues/"+k.r.key+"/runs/"+attempt+"/reports", submission, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
		request.Header.Set("Idempotency-Key", uuid.NewString())
	})
}

func (k *takeRun) ownLaunch(from int) (takePrompt, string, bool) {
	for _, p := range k.prompts[from:] {
		if !strings.HasPrefix(p.class, "new-") {
			continue
		}
		rows := textRows(k.t, k.r.st.Pool(), `select 'task ' || task_key || ' attempt ' || attempt || ' launch ' || launch || ' binding ' || binding_id || ' claim ' || claim_token || ' session ' || session || ' process generation ' || process_generation
			from task_agent_launches where issue = $1 and attempt::text = $2 and launch::text = $3 and binding_id::text = $4 and claim_token = $5 and session = $6 and process_generation > 0`,
			k.r.key, p.attempt, fmt.Sprint(p.launch), p.binding, p.token, p.session)
		if len(rows) == 1 {
			return p, rows[0], true
		}
	}
	return takePrompt{}, "", false
}

func (k *takeRun) identities(when string) {
	pool := k.r.st.Pool()
	rows := textRows(k.t, pool, `select 'launch row ' || launch || ' of task ' || task_key || ' binding ' || binding_id || ' claim ' || claim_token || ' session ' || coalesce(nullif(session, ''), '-') || ' process generation ' || process_generation ||
		' settled ' || settled || ' ended ' || (ended_at is not null) from task_agent_launches where issue = $1 and attempt::text = $2 order by launch`, k.r.key, k.facts.Attempt)
	rows = append(rows, textRows(k.t, pool, `select 'claim ' || token || ' ' || state || ' session ' || coalesce(nullif(session, ''), '-') || ' generation ' || generation || ' process ' || (locator is not null) || ' plugin contract ' || plugin_contract
		from claims where issue = $1 and role = $2 order by token`, k.r.key, k.facts.Role)...)
	rows = append(rows, textRows(k.t, pool, `select 'message ' || delivery_id || ' on ' || claim_token || ' delivered ' || (delivered_at is not null) || ' prompted ' || prompted || ' confirmed ' || (confirmed_at is not null) || ' task launch ' || coalesce(task_launch::text, '-')
		from pending_task_deliveries order by claim_token`)...)
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	if err != nil {
		rows = append(rows, "Dispatch's workflow is unread: "+err.Error())
	}
	for _, attempt := range view.Attempts {
		if attempt.ID == k.facts.Attempt {
			rows = append(rows, attemptText(attempt))
		}
	}
	k.note("IDS %s, target attempt %s: %s", when, k.facts.Attempt, strings.Join(rows, "; "))
}

func attemptText(attempt dispatch.WorkflowAttempt) string {
	var launches []string
	for _, l := range attempt.Launches {
		launches = append(launches, fmt.Sprintf("#%d session %s binding %s retired %t", l.Number, cmp.Or(l.Session, "-"), cmp.Or(l.BindingID, "-"), l.Retired))
	}
	return fmt.Sprintf("Dispatch attempt %s of task %s role %s, plan version %d, current %t, started %t, reported %t, launches %q", attempt.ID, attempt.TaskKey, attempt.Definition.Role,
		attempt.PlanVersion, attempt.Current, attempt.StartedAt != nil, attempt.Report != nil, launches)
}

func (k *takeRun) snapshot(label string) map[string]bool {
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	if err != nil {
		k.note("SNAP %s: Dispatch's workflow is unread: %v", label, err)
	}
	for _, task := range view.Tasks {
		k.note("SNAP %s: Dispatch task %s key %s role %s state %s attempt %s, ready %t, launch ready %t at revision %d, cancelled %t", label, task.ID, task.Key, task.Role, stateText(task),
			cmp.Or(task.Attempt, "-"), task.Ready, task.LaunchReady, task.ReadinessRevision, task.Cancelled)
	}
	known := map[string]bool{}
	for _, attempt := range view.Attempts {
		known[attempt.ID] = true
		k.note("SNAP %s: %s", label, attemptText(attempt))
	}
	for _, query := range []string{
		`select 'launch row ' || launch || ' of attempt ' || attempt || ' task ' || task_key || ' binding ' || binding_id || ' claim ' || claim_token || ' session ' || coalesce(nullif(session, ''), '-') || ' process generation ' || process_generation ||
			' settled ' || settled || ' ended ' || (ended_at is not null) from task_agent_launches where issue = $1 order by task_key, attempt, launch`,
		`select 'take of task ' || task_key || ' at revision ' || readiness_revision || ' attempt ' || coalesce(attempt::text, '-') || ' refused ' || refused from task_take_requests where issue = $1 order by task_key, readiness_revision`,
		`select 'claim ' || token || ' ' || state || ' session ' || coalesce(nullif(session, ''), '-') || ' generation ' || generation || ' process ' || (locator is not null) || ' plugin contract ' || plugin_contract || ' failure ' || coalesce(nullif(failure, ''), '-')
			from claims where issue = $1 order by token`,
	} {
		for _, line := range textRows(k.t, k.r.st.Pool(), query, k.r.key) {
			k.note("SNAP %s: %s", label, line)
		}
	}
	if err != nil {
		return nil
	}
	return known
}

func stateText(task any) string {
	text, err := json.Marshal(task)
	if err != nil {
		return "unread"
	}
	var fields struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(text, &fields); err != nil {
		return "unread"
	}
	return cmp.Or(fields.State, "-")
}

func (k *takeRun) entries() []takeEntry {
	var entries []takeEntry
	for line := range strings.Lines(k.r.logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		e := takeEntry{at: -1}
		e.level, _ = entry["level"].(string)
		e.msg, _ = entry["msg"].(string)
		e.claim, _ = entry["claim"].(string)
		if entry["error"] != nil {
			e.err = fmt.Sprint(entry["error"])
		}
		if text, _ := entry["time"].(string); text != "" {
			if logged, err := time.Parse(time.RFC3339Nano, text); err == nil {
				e.at = logged.Sub(k.booted)
			}
		}
		entries = append(entries, e)
	}
	return entries
}

func (k *takeRun) refusals(from time.Duration) []takeEntry {
	return slices.DeleteFunc(k.entries(), func(e takeEntry) bool {
		said := e.msg + " " + e.err
		return from > 0 && e.at < from || e.level != "WARN" && e.level != "ERROR" || !strings.Contains(said, fmt.Sprintf("role %q is undefined for %s", k.facts.Role, k.r.key))
	})
}

func (e takeEntry) String() string {
	return strings.TrimSpace(fmt.Sprintf("%s at +%s %s %s %s", e.level, tenths(e.at), e.claim, e.msg, e.err))
}

func entriesText(entries []takeEntry) string {
	if len(entries) == 0 {
		return "none"
	}
	return fmt.Sprintf("%d, the first %q and the last %q", len(entries), entries[0].String(), entries[len(entries)-1].String())
}

func (k *takeRun) checkLiveTurn() takeLive {
	if k.live == nil {
		k.check("live-turn", false, "no worker was connected in a turn")
		return takeLive{}
	}
	live := *k.live
	k.check("live-turn", live.served && live.cut == "" && live.ended > 0, "%s in %s was in its turn from +%s to +%s; the daemon held it in a turn just before the end %t; cut by %q",
		live.token, live.session, tenths(live.began), tenths(live.ended), live.served, live.cut)
	starts, prompts := 0, 0
	for _, l := range k.starts() {
		if live.ended == 0 || l.seen < live.ended {
			starts++
		}
	}
	for _, p := range k.prompts {
		if p.live {
			prompts++
		}
	}
	k.check("nothing-in-the-live-turn", starts == 0 && prompts == 0, "%d starts of the checking role and %d messages to it came before the turn ended", starts, prompts)
	return live
}

func (k *takeRun) checkReport() {
	if len(k.texts()) == 0 {
		k.note("SKIP report-accepted: no text came, so the agent had nothing to report")
		return
	}
	k.check("report-accepted", len(k.answers) == 1 && k.answers[0].accepted, "%s, want one that is accepted", k.answersText())
	k.checkReported(k.facts.Attempt)
}

func (k *takeRun) checkReported(attempt string) {
	began := k.since()
	k.check("report-in-dispatch", k.until(takeReportArrives, func() bool { return k.reported(attempt) }), "Dispatch's attempt %s holds a report %t, %s after the wait for it began", attempt, k.reported(attempt), tenths(k.since()-began))
}

func (k *takeRun) reported(attempt string) bool {
	view, err := k.client.WorkflowSnapshot(context.Background(), k.r.key)
	return err == nil && slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt && a.Report != nil })
}

func (k *takeRun) kept(p takePrompt) bool {
	return p.token == k.facts.Token && p.session == k.facts.Session
}

func (k *takeRun) target(p takePrompt) bool {
	return strings.HasPrefix(p.class, "old") && p.delivery == k.facts.Old.ID || strings.HasPrefix(p.class, "new-") && p.attempt == k.facts.Attempt
}

func (k *takeRun) working(token claim.Token) bool {
	return k.r.d.claim(token).InTurn && storedClaimState(k.t, k.r.st.Pool(), token) == supervise.StateWorking
}

func (k *takeRun) checking() bool {
	for _, turn := range k.turns {
		if turn.c.role == claim.Role(k.facts.Role) {
			return true
		}
	}
	return false
}

func (k *takeRun) starts() []*takeLaunch {
	return slices.DeleteFunc(slices.Clone(k.launches), func(l *takeLaunch) bool { return string(l.spec.Role) != k.facts.Role })
}

func (k *takeRun) texts() []takePrompt {
	return slices.DeleteFunc(slices.Clone(k.prompts), func(p takePrompt) bool { return p.class == "other" })
}

func (l *takeLaunch) String() string {
	return fmt.Sprintf("%s of %s generation %d in %s on %q as %s, seen at +%s, %s", l.method, l.spec.Claim, l.spec.Generation, l.session, l.spec.Model, l.spec.Role, tenths(l.seen), cmp.Or(l.outcome, "not served yet"))
}

func (k *takeRun) startsText() string {
	var said []string
	for _, l := range k.starts() {
		said = append(said, l.String())
	}
	return fmt.Sprintf("%d starts of the %s %q", len(said), k.facts.Role, said)
}

func (k *takeRun) textsText() string {
	var said []string
	for _, p := range k.texts() {
		said = append(said, fmt.Sprintf("%s text %s for attempt %q to %s in %s at +%s", p.class, p.delivery, p.attempt, p.token, p.session, tenths(p.at)))
	}
	return fmt.Sprintf("%d task texts came to the %s %q", len(said), k.facts.Role, said)
}

func (k *takeRun) answersText() string {
	var said []string
	for _, a := range k.answers {
		said = append(said, fmt.Sprintf("%s text by the %s route at +%s, accepted %t: %s", a.class, a.route, tenths(a.at), a.accepted, a.text))
	}
	return fmt.Sprintf("%d reports %q", len(said), said)
}

func tenths(d time.Duration) time.Duration { return d.Round(100 * time.Millisecond) }

func (k *takeRun) since() time.Duration { return time.Since(k.booted) }

func (k *takeRun) note(format string, args ...any) {
	at := "before the boot"
	if !k.booted.IsZero() {
		at = "+" + tenths(k.since()).String()
	}
	fmt.Printf("NEW [%s] %s %s\n", k.id, at, strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", " "))
}

func (k *takeRun) say(format string, args ...any) {
	limit := 45
	if k.row.silent {
		limit = 90
	}
	if k.lines++; k.lines < limit {
		k.note(format, args...)
	} else if k.lines == limit {
		k.note("CUT the running lines of this row stop here; its checks go on")
	}
}

func (k *takeRun) fail() {
	k.rig = k.rig || !k.own && k.t.Failed()
	k.own = true
	k.t.Fail()
}

func (k *takeRun) check(name string, ok bool, format string, args ...any) {
	result := "PASS"
	if k.frozen {
		k.note("AFTER THE FROZEN VERDICT "+name+" %t: "+format, append([]any{ok}, args...)...)
		return
	}
	if !ok {
		result = "FAIL"
		k.failed = append(k.failed, name)
		k.fail()
	}
	k.note("CHECK "+result+" "+name+": "+format, args...)
}

func (k *takeRun) cannotSay(name, format string, args ...any) {
	if k.frozen {
		k.note("AFTER THE FROZEN VERDICT, NOT PROVEN "+name+": "+format, args...)
		return
	}
	k.unproven = append(k.unproven, name)
	k.fail()
	k.note("CHECK NOT PROVEN "+name+": "+format, args...)
}

func (k *takeRun) settle() {
	if k.settled {
		return
	}
	k.settled = true
	unserved := func(l *takeLaunch) bool { return l.outcome == "" && string(l.spec.Role) == k.facts.Role }
	k.until(10*time.Second, func() bool { return !slices.ContainsFunc(k.launches, unserved) })
	for _, l := range k.launches {
		switch {
		case unserved(l):
			k.check("launch-served", false, "%s: %s", l, l.wait)
		case l.outcome == "":
			k.note("NOTE a launch of another role is still unserved: %s: %s", l, l.wait)
		}
	}
	imported, err := store.ReadTaskWorkflowImport(context.Background(), k.r.st.Pool(), k.r.key)
	k.check("import-sealed", err == nil && imported.Imported, "the import of %s is sealed %t, %v", k.r.key, imported.Imported, err)
}

func (k *takeRun) finish() {
	k.settle()
	for _, role := range slices.Sorted(maps.Keys(k.others)) {
		k.note("OTHER %d messages to the %s, not counted", k.others[role], role)
	}
	k.identities("at the end")
	quiet := []string{"the Envoy listener answers 404", "controller not registered", "every pane runs as this daemon's own Unix user", "capability "}
	times, first := map[string]int{}, []takeEntry(nil)
	for _, e := range k.entries() {
		contract := e.claim == k.facts.Token && strings.Contains(e.msg, "plugin contract")
		if e.level != "WARN" && e.level != "ERROR" && !contract || slices.ContainsFunc(quiet, func(noise string) bool { return strings.Contains(e.msg, noise) }) {
			continue
		}
		said := e.level + e.claim + e.msg + e.err
		if times[said]++; times[said] == 1 {
			first = append(first, e)
		}
	}
	for _, e := range first[:min(len(first), 20)] {
		k.note("LOG %d times, first %.600s", times[e.level+e.claim+e.msg+e.err], e)
	}
	k.finished = true
}

func (k *takeRun) verdict() {
	k.rig = k.rig || !k.own && k.t.Failed()
	result := "GREEN"
	switch {
	case len(k.failed) > 0:
		result = "RED"
	case !k.finished:
		result = "NOT RUN TO ITS END"
	case len(k.unproven) > 0:
		result = "NOT PROVEN"
	case k.rig:
		result = "RED, by an error of the rig itself"
	}
	original := ""
	if k.row.silent {
		original = "; original stage " + cmp.Or(k.original, "NOT RUN")
		if k.original == "RED" && k.row.fileModel == "" {
			original += ", the import fault this row expects"
		}
	}
	k.note("VERDICT %s%s; failed %q; not proven %q; known faults %q; ran to its end %t; error of the rig or a stop %t: %s", result, original, k.failed, k.unproven, k.known, k.finished, k.rig, k.row.name)
}

func copyDatabase(t *testing.T, from string) string {
	t.Helper()
	ctx := context.Background()
	server := os.Getenv("LEGION_TEST_PG_DSN")
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name, err := testdb.RandomName("upgraded")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `create database "`+name+`" template `+from); err != nil {
		t.Fatalf("copy %s: %v", from, err)
	}
	dsn, err := testdb.DatabaseURL(server, name)
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

const upgradeOldHalf = "H4sIAAAAAAAC/60ba3PbNvKz/StgzjkiU5Z2em3nRq1yk9pu6qsT52z38iGXUWgSkhhTpEJQfozr/377AECQovzI1ZOJSDwWi33vAlzEyUU8lSKN5bwsNjez+aKsauFvbnhJWdTyuvbgURZJmWbFdOezKgtqqKqy" +
	"Uvg0mdOIrNyZ0Ps8XtBvSf8v4nq2M8lyiQ/YoPIskdSl6gog0mMtVQ3P9JjNpbcJD9Osni3Po6Sc73wGHJOdxfR65/KHbp/6HF/N4monl9OsLHZ4GzsZYF4Vcb4TLzLvSROSPM7mT5xSFpNs+rQ5i1ms5NOmVMuC" +
	"ifMVk3Ym8cUTZ6rlQlaX2VOxRFZexRnIRLC5Wd8spFguplWcyl/jpFYCmL5ManG7ufGuKj/LpA7FoVJLGYqzrM7h56TE/8/KC1mE4lQqBYsIFpXNjVdVnU0AjnjEn5nzdjk/l5V41B/sYnOD1laPm/Dho1nmKLuU" +
	"Qjx2Vg6j35fVhaw2N07ruIYtv6prOV/Uj9vUa1nIKq6RNg/+LWFXP35PBAfNe9zGzssy39w4ztPHbslw+Q2sAOZk867NfN3ssP9wH7gM1iUU72eyko/n575E4lUyDcUeKl41x0fYHBAPn05knMxkCrgzgXkvBp+G" +
	"8A4uWtq06FVSWsnDh6SSgOUvZVnrcW/KVObYU9OTxex4IQvx9X+NLO2VoLXqqwGBBf7AoD4a3gNRgDTHy1ploIllNX8aRAPmGAg/ycsrmX4VYoYTk2WRAPNV/QdLx5GML6Vfi+faD0RnAbJlUlZiHIqqvBLDkaji" +
	"AgSIiKTZtlHEc9kIxkYF/BOCDHiEvIQmGVf5jZbmjfOlujGifXd7650vsxyW80JnDmIlq1BM4lxJ/XMXilsPgcPIRR4XIGvnvWNotV5wgHMzElDBxdXNfSvjDAKKA9cvTsPuiBp1dLIsfKBWhHSBEUDlLlFFjqQG" +
	"ATibSU18vyYS60n4VJEe4BNtiB8RjUDcBUA6y8I+YM56oSAGMX8QCrCn2W8oNHRiC3KFmJ7U18htHXtEv4Drn1agD6kPS+dyUmOvCSiif5VZ4Zcqei1rWVz63h/vXp+82j8YH/9x5gW8/jdeREELTM8mAuIWBABT" +
	"TsBvgdQhyOAnat8aiSLLxbNnYovDm+hQ+fAEpFTRQVW9LeuD60zVgSb3r3Ed5ziAiLKxqMpygsALeYXe4B2+HxdI3yuwOKg3b1+dnfp1EOjBUTKZRmRDlBhZ/b9t2Ex9AJpwfobtSDl1kk1vyyvwAKe1XODbENc8" +
	"dltwVVojBPrHVX2agLtIZvuZWuAvo6U6jQt0KOr2PCvi6mYoeui6f3j67tXZ3m9ecAfkfREKjn0i7cxv7wIkBOAJtAf2IdqpXOTlzVwW9TtoP574HoSYucQGWYFQU/AHTwCPgqLojOWH2EUyMxo5kk+0d1bgvvcQ" +
	"n3C/36Eeq4gFjvQhbsUmlEDTEqVlskSMfA+nR/NUaxsLDVCwXiqQ1DK94fEVBD+INW7JN6CAICBJPBiF6bvdXVdSYOdm2hhhA+rbqdhWXthagIUJVgXXpjR69Iio+7AAtwN83tGhoSbQrLMcj4QFF7wMvTP8SZyB" +
	"0AFwCJCj3+IiLSeTvRJB1fJEflkCD25Pl/M5CYIXoyydS0GzPHS883lWDwn0iUzKKlW/kYf5j6zSLIEeD4d6sBCIforreF6LoV27R5jT2BFLhEdoAqWXBW28IzVxoa6A/LFSLAewq8u4Eol4jjjtIfQYgzlYkuwL" +
	"gk8E0vKKvL+PiATYGNUQGqNxwbGEwRZiSzOYTGAqKCcaiRkTit/9KrqQYL+SSJlgAacjpDuGtio3iSaxn4RMzF6BcVhYz8Bm8iQM9rJCxKJeVoWoZ3EtpqVUorxHkggT2DME5O9QWkD9NNarwoOCIcAUScKBCeWz" +
	"L8B9aYTXzOwlLiyOyUd0mkvgID+CtBRIo3MJ7l1q7YtIHHzgBUZY0AtJJdgUiDqABMdH+7A3/BdPUFIyCI1YskE2hrRjib3TJiYGamieQMd/0cOzd9MLAHlo9UiH3vqtCaqbAQwFXU+pCFvyqoEm0azM0xOpwHQo" +
	"fzegpqqOwNZmi5psENDbrokpWEStOCWvb3/PinQodIYWvS4LeccSKa8zCGUBO0DBJ/NFzQniADFv4TNtYedFqixSVygRxtlegfTrZuA9mgYgZijyGJpm+MoO17pd0h5nqG5pj8cNcnSNi5pML/oNqKD873947nA4" +
	"FD/s8vubLM8hi+RGTT0ExpLeuOQqUsBz6PCD6N9LWd2clFc+RAOh+KRkDs5F+Po3wfDYfx6ICQT9AoJurEyM61hdjFNODjJQiytKK0iwxsQBENC/vQDDkbLTwrxhDBTLlCiWeR5gWLaxYdZgqRqJgaXAgKbmZRID" +
	"W8wsRoEWMSs2awWfQs0PK9kBCAd4jGea0qF4ZuG3gxAiTifGYG0GFpABQA77Fk4DBpUe/5vJPF2nXv36BbKoubtd/4Q6BCANpcScMzgyN2SUEKQrUFfggkVRoqegNBNhrNHNZgjqJu6J1RMlODRIhGJ1c6HAXRm1" +
	"pWdXaanhSHOICant+pbZWY95BenV1S/wJJeUGJZlyvshm4poaVuKLkkmEmTMOjUFA5MZha5gF8nbDNkSPNpzaU32PTABfUQHa4R5G5h+tq/oBtAKohx44SPVHIJ/Kzk8FNzwC4p2m+F3ml5d3X6qapulclmA2C0o" +
	"OVeBeCl2YYkHmJCaBB/2awhQlyhFGYveiv/zrGV3nO96+f/JkSIUE62jtuDFPVglQH0Sf/7ZFqyRo6Grm9AcQmzJZ5EYxY7Ia9t8xeA7/Z7jo1ZEfVWy77TQUSaFUocewnclKtay0FVPIzbjxwhMRz6eJNpOAPB3" +
	"8Vy0g4AH0SSbC69GDlzj8/9J/i5KfntjqZzE4JefrL0s3pS1Rto6EA+spRgJHhLp2tXN4X6/De4IkQWA7axnlhIxR0RIHjJajdHAwHw7evHj7hcn8llBwDbp0lzwFOmhddcYq7/AILXZcsehPSIOOXInvtc1Ina6" +
	"tkrEhwzRKUTpMvXxRCL6Xd4oiH3ZVQeByTeQzByZU8cHAvRxnQUx9sPv00dEnyGaAO6ojFN/xdwZ0zAUHcOH0aTq2AokdEZ1c3j6FgwgRDvkoD296QftRNiLlGMo1+OMRZisWEo9ljiAGSOGXD6+Gdjaa1CmBfzT" +
	"dMU0rxcQOuSOh/lu92uiR436fIl7viDR3SgXLAm6LyvOUMTAiKMv0o04hr0RtOu2OAeBxrGKumEdpl97nT+K3K6kpXeLVoRtd+VEe5jROg9zmHIK2u8Ridodb6J9RwYTrUrS6joS0BLRj4gTwkA/BDkL3MaEjmWA" +
	"Xu4xza2u5wxRMSa2vKPParCVckg6ssG3Gh/8gEvoQ7NdygL1Wc6wGwnbEvvQTaD5sAZBFvQUCnPkMxSmzHJntd7RX1J7Ilmj2C25oH1GRy0RbtpC52Dgto2whmWwbu1Q95mNVhK6zHj3GMG2mo0iu/lkwenqHDTY" +
	"nvPO0YPtmLcPIhxQta594ZHE0JjDPZTwlgpgJQePGoaCbGRrAGVZitMiPD6w0KvuWYLtKZs2GGDPCpp+20RxRK9W9XjFriYUZDwhjyDR18FlKIgaoAKgQgqTiBSHoBFxKwAuN8MuV1ZMROjuWRc0wOk3OfcXTFRt" +
	"0h1XUyWiKIqLm8CWc7lUUF4BhusyXU5zCRYDARjapHZTQqeWuAQ6fAE6XHp2rs4T2VgXsllyMb2O9socU1tIq5XP+GArvJ6V5rjo4UWJrOtXNQEjLs51RtZUplP7FAdL3TDFZPcDslhigCbZx4r9+RgHLcaYZyuw" +
	"ZGNq9JMgCIZDZEMr+U5EWaV42nfDVvBT6MLWRYKHoacd6OuqC2kbPtXYH4auOtAxlhnTXPDwzQaohaoT7VVAv87La14mS/H/Ab9AJuG+LuKbHNy4u5KeapfIuhuA7Hge83RTX9HzG7jz+NqH/VNFrLUNmjzWXW3A" +
	"k0xiVIPSSjCYOnj0lo7Lc/Qq/iBLB5j2Yx3525cv+XXA7wJPbVu9usH0o+1t9esG099UHlqjWs1m7CzG8EtbAztc/BPIY9vMWHCACl5NvYi3FU+n/kVD5AtdouJO3u34ggJRAhLACISot0ClVlaDQWgKLIMMXW57" +
	"G1On5jGAzKS6gUb6DbUoImr8gPCXtJkljqaDB82oAZ9xGL6ZXnsyAm7EDLFtP78Ug4FZRaZmGRLWtaLNhTES0hFOlYvBw8KuBcfkO2uFRyslksDR4m9f2o4xy5Oha3uQabVkbHeb1ra8tMe0RWmhLyKsDHM6BvMY" +
	"vEpKuycaJ2WcS5VIvzXlpR43PicUBkFD/RlYSi2IDKG9FvaPuX9Apcqy5nIlphP3DEX4OG4wHNKQrzGFmm8kSmuZ1khgI3zrRVyVyypBFeGHFlakHnSe5hjQ+ywRDqVTqLXItfVR2xv8Qc5hkDHQwcaD+rRmS22y" +
	"4hRcy8EfX9ciT+d5X4X8olSZRsY83kt35DTOhp9VlBENB2UDsBdtx7X34dyoJkVlAyobs2nBpNaxvk4UgLLbWOV+/UxW9VNhBgaRwD0T9JDx6kTQ2RU7YaeAojbmApSjWDOW+pqh5qAKPaRmXu8ux2jGv238mzvP" +
	"sPm+ecZvuvOMNN87kUNgSigGj428+EaKDv4wGmxiPwqgOXDWeW9PyH9y/B5rWP/Y3XWDdwTUZLGcvenbeiMN10geF4RcNDtI8h0MrLNgmKyZO3wYDPsy9xhI29ZP4MrneJRsgttQ7HJG0aSZWHZZk7s6+SkSRSNk" +
	"U1V+t/nImS524ylgU+vy7Y743sKW7jv4soxzf2W7Qee6QKccRZdt7CSBeG9/4YoU1SNjRNDJzSB2Aspsf/FCsbqUudTw6MM+rfuuPeoh+r3nb4SqEXdo+O5TKByhMS/mjDcCYvDpnG5nDPSbe86km/SFytWDu06+" +
	"ZCvWNnvF6m0ftal0i5nVejRNusXkpHIQ0BOv/GFZzORVeGg8fOBgQ98hWzfsyJ4o3n3Awt7Hn4RDF9wuLQ4mvUUN7LA3Lu6Xre17D0j6utZQhhnVQoOB8OUyplbM92vVqpLb6KubggyCdbEsB+VWyPhWC0gYvy1R" +
	"3AZYQRhYkdO3nPnlhO9HAAPRPhjMqOL4AilqWj7sfsTyob6Ncj81qQ0LIrA80OqLKCdNxRBr9UzNQhzu4zmGXqGDkTWr5jbyyMVlc8NE43gdjQce5ykrNt20RDT1mIjv9QL2nHt60HUh+ZykTX+d1w5X81pfZ7KU" +
	"92EwErSy2U5eYeSXT+qdqSXkGyOds6x0kj8lVn7qEMPwB7HWvOk79GNcuHiPF09YTjrU98IGVHeZO4doeDBjnvl69FiY+rGK9pY1gQBehMITnrm1pM9PVijrpEBfc1mibS/BzlF9jBcjgvRfVzKmjkmCTfbyADoQ" +
	"IkmBEqnvANFRNiAkEvDyXRU3y2m331xQWhEzvTdv82m3ShwacagbNifQ5n6I9jbh6s0R22PSu7+AzhFVh8kTuWLxrC0X9tW5EG/bnJvxts1cke+5aNLjsOzJe4+pKXUFdsVTOZVAs+rKdfxRc6zJF+3w5MSelI5E" +
	"s2UOb9rXK5pebRjBSmxZ9SiLOs4K5bcp1dxAPQN2YBsd6q/QathrYw0hMpbe5ryTPBXaVLqTgFHxdvTd7q6RcLC07umotcA0Gm2ZokleKPp032Ggu5nAuWWChPNXhMDdmeG4Of1ybmKQ8tpmPg9DCxesEoHW4hBv" +
	"oFxyNBc1tmtHAfCFL/mQuzU3bzJ7mtnYynYBvyGbAl51L78QPwrpzkEj29yDQUHu0YkuMcIOKUKXBoa+W4bAW+zX8GmdRPeLTfcI3w2d2UJqKhh54Zh6Lp1zdDPZFRHtpFdTpjcHp6evXh80MSYG7Np5k7q22dWW" +
	"4xbzLM6YLHWutZgbW5yQ9Uku2WNjF3QY0fT2MKZH1BterSN6QKeY+uK6Pcwka79nrjFcSLnYB7acA0fpKwc+yyxVPa2k2j99Cz50uZiOvW/4O4Ex2zivd6pdK9XNK5P1AJxek93RLggz6+hNXKkZJGFEluZThNWk" +
	"wXfD++ZrhfdVVstfs5w/WAgFr7Bb/vj992vzjwZUj7gcHfx61r4cW5N9Md92tCnQ+qojVWDqY6Wjkoe/2kCP2DqJegfEkMT2qQ/AHkeOOJ1nRedAqyiwfkTu3PlY4ejg9eHx2/HZwenZ+N3rMTDaCx63RionIOS0" +
	"khYjgN3k7JSToh+5/yQLpKKWFcCA0eNzIAUm8IssNRdWp5hL1GOQhOwyq290UAByRZ/LQKD6SXxDQyPDAHj/pANXiOR+fokwNOAxtPgBV93SqlwII58C94ufqyiB8IBfAIRdkA/7SaSelICBrmUzzRmMuptjp9eL" +
	"kddUemCtseUN0+/gWibMGku2eyMPG1HY4W48gR8d/Q877psaqzwAAA=="
