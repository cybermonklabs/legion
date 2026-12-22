package w3

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

var linkRE = regexp.MustCompile(`dispatch://[^\s),;]+`)
var shaRE = regexp.MustCompile("`([0-9a-f]{8,40})`")
var rowRE = regexp.MustCompile(`^- (found-rows|rows-md) ([0-9]+)(?: and ([0-9]+))?`)
var pinRE = regexp.MustCompile("`((?:found-rows-archive-md|found-rows-md|rows-md)@v[0-9]+:[0-9]+)`")
var owedRE = regexp.MustCompile(`evidence owed \(([a-z0-9-]+)\)`)

// rowPassRE is the result clause a row line may give after its evidence link: a check's standing
// pass, by the first 8 characters of its result id, at a head ("c-found-rows-md-761 pass 1bfec80d
// at 6a315487f1e9"), with the parenthesis after it that names the versions the pass is judged under.
var rowPassRE = regexp.MustCompile(`c-[a-z0-9-]+ pass [0-9a-f]{8} at [0-9a-f]{12}(?: \([^)]*\))?`)
var reviewRE = regexp.MustCompile(`^- #(5701|5734) review ([0-9]+) (item [0-9]+|request [0-9]+|blocking [0-9]+|minor [0-9]+|note after item [0-9]+)`)
var threadRE = regexp.MustCompile("^- #(5701|5734) thread .*`(PRRT_[A-Za-z0-9_-]+)`")
var generatedRowRE = regexp.MustCompile("^- ([0-9]+) at `")
var fixAtCauseRE = regexp.MustCompile("c-fix-at-cause`? pass `?([0-9a-f-]{36})")
var separateFixRE = regexp.MustCompile("fixed in separate (#[0-9]+) at its head `([0-9a-f]{12})[0-9a-f]*`, merged as `([0-9a-f]{12})[0-9a-f]*`")
var forcedBaseRE = regexp.MustCompile("forced, base `([0-9a-f]{8})[0-9a-f]*`")
var controlBaseRE = regexp.MustCompile("[Cc]ontrol ([A-Za-z0-9-]+)[ ,(].*?base = merge base `([0-9a-f]{7,40})`")
var controlNameRE = regexp.MustCompile("control ([0-9]+-[a-z-]+)")

// relayWaitRE is a call of #5200's row to a publisher, collect or the stand-in's reply, the waits
// main's receive, reply flush and publisher bounds already end on their facts.
var relayWaitRE = regexp.MustCompile(`\b(connectPublisher(UntilTheDeadline)?|publishUntilAcknowledged|publish|collect|replyUntilTheDeadline|reply)\(`)

// contextTestForwardCase is the forward case of #5734's
// TestAnEnvelopePastTheMaxPayloadIsRefusedBeforeItsContextIsRead at 26bc6a24, by kind and ordinal:
// the forward of every window and its two window rows (:143-150) and the stream's last message
// after the refused forwards (:165).
var contextTestForwardCase = map[string]bool{"stmt 47": true, "stmt 48": true, "stmt 49": true, "stmt 50": true, "assert 17": true, "assert 18": true, "assert 22": true, "row 6": true, "row 7": true}

// History is an earlier version of the body and the head it was written at.
type History struct {
	Body, Commit string
}

// Importer reads the ledger of a body into rows.tsv and findings.tsv. Each citation's text is the
// cited lines at the earliest history version whose same entry holds the same citation, so a line
// number carried unchanged while the code moved under it fails at the head.
type Importer struct {
	Repo             *Repository
	Head, Main, Base string
	History          []History
	paths            map[string]map[string]bool
}

func section(body, heading string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "### ") {
			in = strings.HasPrefix(line, heading)
			continue
		}
		if strings.HasPrefix(line, "## ") {
			in = false
		}
		if in {
			out = append(out, line)
		}
	}
	return out
}

// RowLines maps each row number of the Rows ledger to its line, in ledger order.
func RowLines(body string) ([]string, map[string]string) {
	var ids []string
	lines := map[string]string{}
	for _, line := range section(body, "### Rows ") {
		m := rowRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, n := range []string{m[2], m[3]} {
			if n != "" {
				ids = append(ids, n)
				lines[n] = line
			}
		}
	}
	return ids, lines
}

// LedgerRowLines maps each row of the body's Rows ledger to its line, as w3ledger writes it
// ("- 132 at `rows-md@v90:136`: ...") or as a ledger written by hand does ("- rows-md 132 (...").
func LedgerRowLines(body string) map[string]string {
	_, lines := RowLines(body)
	for _, line := range section(body, "### Rows") {
		if m := generatedRowRE.FindStringSubmatch(line); m != nil {
			lines[m[1]] = line
		}
	}
	return lines
}

// rowTest is the code span right after a row line's pinned key, where the ledger names the row's
// test as the spec's table does: "- rows-md 132 (pinned `rows-md@v90:136`), `api_test.go` (...".
func rowTest(line string) string {
	at := strings.Index(line, "(pinned ")
	if at < 0 {
		return ""
	}
	end := strings.Index(line[at:], ")")
	if end < 0 {
		return ""
	}
	rest, ok := strings.CutPrefix(line[at+end+1:], ", `")
	if !ok {
		return ""
	}
	name, _, ok := strings.Cut(rest, "`")
	if !ok {
		return ""
	}
	return name
}

// rowEvidence is a row line's evidence: its first link to a comment on INFRA-7852, with the result
// clause the line gives (rowPassRE) after it, so the ledger keeps both.
func rowEvidence(line string) string {
	for _, link := range linkRE.FindAllString(line, -1) {
		if !strings.HasPrefix(link, "dispatch://INFRA-7852/comment/") {
			continue
		}
		if pass := rowPassRE.FindString(line); pass != "" {
			return link + "; " + pass
		}
		return link
	}
	return ""
}

// separateFixEvidence is the evidence of a row fixed in a separate pull request: that pull request,
// its head, its merge and the row's forced control, as c-rows-done reads them ("#8659 at
// 6805d34c41d9, merged f1efd2bcebb7; control c-fix-at-cause 9dc10a30 (forced, base ecd20586)").
// A line that does not give each of them keeps the bare result id.
func separateFixEvidence(line, result string) string {
	fix, base := separateFixRE.FindStringSubmatch(line), forcedBaseRE.FindStringSubmatch(line)
	if fix == nil || base == nil || len(result) < 8 {
		return "c-fix-at-cause:" + result
	}
	return fmt.Sprintf("%s at %s, merged %s; control c-fix-at-cause %s (forced, base %s)", fix[1], fix[2], fix[3], result[:8], base[1])
}

// removedPart is the removed-assertion list of a row line, the one part of it with citations that
// the generated ledger writes.
func removedPart(line string) string {
	if at := strings.Index(line, "Replaced on purpose"); at >= 0 {
		return line[at:]
	}
	return ""
}

// reasonPart is what a finding line gives after its review's own words: the disposition the
// generated ledger writes.
func reasonPart(line string) string {
	if _, reason, ok := strings.Cut(line, " — "); ok {
		return reason
	}
	return ""
}

func findingID(line string) (id, pr, kind string, ok bool) {
	if m := reviewRE.FindStringSubmatch(line); m != nil {
		return m[1] + "/" + m[2] + "/" + strings.ReplaceAll(m[3], " ", "-"), m[1], "review", true
	}
	if m := threadRE.FindStringSubmatch(line); m != nil {
		return m[2], m[1], "thread", true
	}
	return "", "", "", false
}

// FindingLines maps each review item and unresolved thread of the findings ledger to its line.
func FindingLines(body string) ([]string, map[string]string, error) {
	var ids []string
	lines := map[string]string{}
	for _, line := range section(body, "### Review findings") {
		if !strings.HasPrefix(line, "- #") {
			continue
		}
		id, _, _, ok := findingID(line)
		if !ok {
			return nil, nil, fmt.Errorf("unrecognised finding line: %s", line)
		}
		ids = append(ids, id)
		lines[id] = line
	}
	return ids, lines, nil
}

// resolve finds the repository path a ledger's short file name means at commit. The ledger names
// the listener's and the bus's files by base name, so those two packages come first; a name both
// hold, or one no unique path ends with, stays as written.
func (im *Importer) resolve(commit, name string) string {
	if strings.HasPrefix(name, "packages/") {
		return name
	}
	if im.paths == nil {
		im.paths = map[string]map[string]bool{}
	}
	set, ok := im.paths[commit]
	if !ok {
		list, _ := im.Repo.Paths(commit, "packages")
		set = map[string]bool{}
		for _, p := range list {
			set[p] = true
		}
		im.paths[commit] = set
	}
	bus, listener := set["packages/envoy/internal/bus/"+name], set["packages/envoy/cmd/listener/"+name]
	switch {
	case bus && listener:
		return name
	case bus:
		return "packages/envoy/internal/bus/" + name
	case listener:
		return "packages/envoy/cmd/listener/" + name
	case set["packages/envoy/"+name]:
		return "packages/envoy/" + name
	}
	var found []string
	for p := range set {
		if strings.HasSuffix(p, "/"+name) && !strings.Contains(p, "/testdata/") {
			found = append(found, p)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return name
}

func (im *Importer) block(commit, file string, start, end int) string {
	return im.Repo.Lines(commit, file, start, end)
}

func sameCitation(list []RawCitation, c RawCitation) bool {
	for _, o := range list {
		if o.Name == c.Name && o.Start == c.Start && o.End == c.End && o.Pin == c.Pin {
			return true
		}
	}
	return false
}

// cite records each citation of text; earlier holds the same entry's text in each history body,
// oldest first, or "" where that version lacks the entry.
func (im *Importer) cite(text string, earlier []string) []Citation {
	var older [][]RawCitation
	for _, h := range earlier {
		older = append(older, ParseCitations(h))
	}
	out := []Citation{}
	for _, raw := range ParseCitations(text) {
		c := Citation{Start: raw.Start, End: raw.End, Pin: raw.Pin, AtHead: raw.AtHead}
		switch raw.Pin {
		case "named":
			full, err := im.Repo.SHA(raw.Commit)
			if err != nil {
				full = raw.Commit
			}
			c.Commit = full
			c.File = im.resolve(full, raw.Name)
			c.Text, c.CarriedFrom = im.block(full, c.File, c.Start, c.End), full
		case "main":
			c.File = im.resolve(im.Head, raw.Name)
		default:
			now := im.Head
			if raw.Pin == "base" {
				now = im.Base
			}
			c.File = im.resolve(now, raw.Name)
			for i, list := range older {
				if !sameCitation(list, raw) {
					continue
				}
				then := im.History[i].Commit
				if raw.Pin == "base" {
					if mb, err := im.Repo.MergeBase(then, im.Main); err == nil {
						then = mb
					}
				}
				if text := im.block(then, im.resolve(then, raw.Name), c.Start, c.End); text != "" {
					c.Text, c.CarriedFrom = text, then
					break
				}
			}
			if c.Text == "" && raw.Pin != "" {
				c.Text, c.CarriedFrom = im.block(now, c.File, c.Start, c.End), now
			}
		}
		out = append(out, c)
	}
	return out
}

func (im *Importer) earlierRemoved(id string) []string {
	var out []string
	for _, h := range im.History {
		_, lines := RowLines(h.Body)
		out = append(out, removedPart(lines[id]))
	}
	return out
}

func (im *Importer) earlierReasons(id string) []string {
	var out []string
	for _, h := range im.History {
		_, lines, err := FindingLines(h.Body)
		if err != nil {
			out = append(out, "")
			continue
		}
		out = append(out, reasonPart(lines[id]))
	}
	return out
}

func (im *Importer) Rows(body string) (Table, error) {
	out := Table{Header: RowsHeader}
	ids, lines := RowLines(body)
	if len(ids) == 0 {
		return out, fmt.Errorf("body has no Rows ledger")
	}
	cells := section(body, "### State cells")
	for _, n := range ids {
		line := lines[n]
		pins := pinRE.FindAllStringSubmatch(line, -1)
		pin := ""
		if len(pins) > 0 {
			pin = pins[0][1]
			if n != rowRE.FindStringSubmatch(line)[2] && len(pins) > 1 {
				pin = pins[1][1]
			}
		}
		document := ""
		if at := strings.Index(pin, "@"); at >= 0 {
			document = pin[:at]
		}
		row := Record{"id": n, "document": document, "pinned_key": pin, "test": rowTest(line), "ledger_text": line, "removed_assertions": removedPart(line)}
		switch {
		case strings.Contains(line, "R2’s second end") || strings.Contains(line, "R2's second end"):
			row["end"] = "2"
		case strings.Contains(line, "fixed in separate"):
			row["end"] = "1-separate"
		default:
			row["end"] = "1"
		}
		row["evidence"] = rowEvidence(line)
		written := row["evidence"]
		if row["end"] == "1-separate" {
			if m := fixAtCauseRE.FindStringSubmatch(line); m != nil {
				written = "c-fix-at-cause:" + m[1]
				row["evidence"] = separateFixEvidence(line, m[1])
			}
		}
		if m := owedRE.FindStringSubmatch(line); m != nil {
			row["owed"], row["wait"] = "true", m[1]
		}
		if m := controlBaseRE.FindStringSubmatch(line); m != nil {
			row["control"], row["base_role"], row["base_commit"] = n, "merge-base", m[2]
		} else if m := controlNameRE.FindStringSubmatch(line); m != nil {
			row["control"] = m[1]
		}
		if strings.Contains(line, "State cell written") || strings.Contains(line, "State cells written") || strings.Contains(line, "linked by its State cell") || strings.Contains(line, "linked by the State cell") {
			row["state_document"], row["state_key"], row["cell_text"] = document, pin, "written: "+written
		}
		for _, cell := range cells {
			if strings.HasPrefix(cell, "- ") && strings.Contains(cell, "row "+n+" at ") {
				row["state_document"], row["state_key"] = document, pin
				if p := strings.SplitN(cell, "``", 3); len(p) > 1 {
					row["cell_text"] = p[1]
				}
			}
		}
		row["citations"] = Encode(im.cite(row["removed_assertions"], im.earlierRemoved(n)))
		if row["end"] == "1" || row["removed_assertions"] != "" {
			file, removed, err := im.Repo.RemovedAssertions(im.Base, im.Head, row["test"])
			if err != nil {
				return out, fmt.Errorf("row %s: %w", n, err)
			}
			var parts []string
			for _, r := range removed {
				parts = append(parts, fmt.Sprintf("%s:%d-%d `%s`", r.File, r.Start, r.End, r.Text))
			}
			switch {
			case file == "":
				row["removed_assertions_derived"] = "test not found at " + im.Head
			case len(parts) == 0:
				row["removed_assertions_derived"] = "none in " + file
			default:
				row["removed_assertions_derived"] = strings.Join(parts, "; ")
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

func (im *Importer) Findings(body string) (Table, error) {
	out := Table{Header: FindingsHeader}
	ids, lines, err := FindingLines(body)
	if err != nil {
		return out, err
	}
	if len(ids) == 0 {
		return out, fmt.Errorf("body has no review-finding ledger")
	}
	reviewItem := regexp.MustCompile(`\((?:review ([0-9]+) )?(item [0-9]+|request [0-9]+|blocking [0-9]+|minor [0-9]+)`)
	for _, id := range ids {
		line := lines[id]
		_, pr, kind, _ := findingID(line)
		row := Record{"id": id, "pr": pr, "kind": kind, "ledger_text": line, "reason": reasonPart(line)}
		row["citations"] = Encode(im.cite(row["reason"], im.earlierReasons(id)))
		if kind == "thread" && row["reason"] == "" {
			row["repeats"] = threadTarget(line, ids, reviewItem)
		}
		if m := shaRE.FindStringSubmatch(row["reason"]); m != nil {
			row["fix_commit"] = m[1]
			row["commit_role"] = "fix"
			if strings.Contains(row["reason"], "on `main`") || strings.Contains(row["reason"], "at `main`") {
				row["commit_role"] = "main"
			}
		}
		row["link"] = linkRE.FindString(line)
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// threadTarget finds the review item a thread line says it repeats: "(review 1 item 1; ...)" names
// the first review of its pull request by ordinal.
func threadTarget(line string, ids []string, reviewItem *regexp.Regexp) string {
	m := reviewItem.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	pr := strings.TrimPrefix(strings.Fields(line)[1], "#")
	var reviews []string
	for _, id := range ids {
		parts := strings.Split(id, "/")
		if len(parts) == 3 && parts[0] == pr && (len(reviews) == 0 || reviews[len(reviews)-1] != parts[1]) {
			reviews = append(reviews, parts[1])
		}
	}
	ordinal := 1
	if m[1] != "" {
		ordinal, _ = strconv.Atoi(m[1])
	}
	if ordinal < 1 || ordinal > len(reviews) {
		return ""
	}
	return pr + "/" + reviews[ordinal-1] + "/" + strings.ReplaceAll(m[2], " ", "-")
}

// SettleSymbols keeps each first-end item on its own declaration where the head still has it, and
// otherwise moves it to the declaration the ledger names for its group.
func SettleSymbols(repo *Repository, head string, table *Table) {
	for _, row := range table.Rows {
		named := row["ledger_symbol"]
		if row["end"] != "1" || named == "" {
			continue
		}
		if _, err := repo.Symbol(head, row["symbol"]); err != nil {
			row["symbol"] = named
		}
	}
}

var callNameRE = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\(`)

// renamedWatcherHelpers are the head declarations main moved the bodies of #5052's helpers into,
// each reached from the helper's old name, and the test main renamed.
var renamedWatcherHelpers = []string{"setupSessionsTestAt", "newListenerDeliveryHarnessAt", "trailingListenersOn", "newBrokerRigWith", "claimRoleBeyondTheSessionCacheOn", "stalledSessionsRigOn", "TestRunSelfHealthMonitor_LeavesAMissingRoleBucketToTheOperator"}

const renamedWatcherReason = "Main moved these helpers' bodies into helpers the old names reach: `setupSessionsTest` to `setupSessionsTestAt`, `newListenerDeliveryHarness` to `newListenerDeliveryHarnessAt`, `trailingListeners` to `trailingListenersOn`, `newBrokerRig` to `newBrokerRigWith`, `claimRoleBeyondTheSessionCache` to `claimRoleBeyondTheSessionCacheOn`, `stalledSessionsRig` to `stalledSessionsRigOn`, and renamed `TestRunSelfHealthMonitor_RestartsWithoutItsRoleBucket` to `TestRunSelfHealthMonitor_LeavesAMissingRoleBucketToTheOperator`; the hunks' lines are in those"

const refillingCommentReason = "`6f399ccfdcae` kept of #5052's comment the fact the code cannot show, that `StopWatch` also stops the watcher `replaceWatcher` puts in the store later; why each stop follows its open is in that commit's message (the comment rule of the repository's `AGENTS.md`)"

// ApplyWatcherReasons gives #5052's adapted items the reasons for their adaptation. An item whose
// text the head holds in one of the helpers main moved its helper's body into, or whose head
// declaration calls one where the item called a name it extends, has the rename's reason, and
// newListRig's rewritten comment has its own; any other adapted item of the group has none.
func ApplyWatcherReasons(repo *Repository, head string, items []Item, table *Table) {
	names := renamedWatcherHelpers
	byID := map[string]Item{}
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, row := range table.Rows {
		if row["group"] != "watchers-carried" || row["reason"] != "" {
			continue
		}
		it := byID[row["id"]]
		if path.Base(it.File) == "refilling_test.go" && it.Decl == "newListRig" && it.Kind == "comment" {
			row["reason"] = refillingCommentReason
			continue
		}
		reason := renamedWatcherReason
		file := strings.SplitN(row["symbol"], "#", 2)[0]
		matched := false
		for _, home := range TextHomes(repo, head, file, it) {
			for _, n := range names {
				if home == n && !matched {
					row["symbol"], row["reason"], matched = file+"#"+n, reason, true
				}
			}
		}
		if matched {
			continue
		}
		d, err := repo.Symbol(head, row["symbol"])
		if err != nil {
			continue
		}
		for _, m := range callNameRE.FindAllStringSubmatch(it.Text, -1) {
			for _, n := range names {
				if m[1] != n && strings.HasPrefix(n, m[1]) && strings.Contains(d.Text, n+"(") {
					row["reason"] = reason
				}
			}
		}
	}
}

// The adapting commits of the groups whose items later commits changed again since their first
// adaptation, separated as Fields reads them, and each later commit's reason, with the ruling or
// plan step it follows. Ruling d2a4003e's class fix changes no line of the #5200 consumer-read
// group's file, so that group names the three commits that did.
const (
	consumerReadReforgeCommits = "f18be9336aef; 3ff23a98de64; 1afc6b27bb61"
	consumerReadReforgeReason  = "f18be9336aef: the consumer read takes ErrSessionConsumerNotFound and the re-forge reads the newest frame, in main's testwait.Until form; " +
		"3ff23a98de64: a read that fails at the give-up's deadline ends its wait as the give-up (dispatch://INFRA-8446/comment/665e1675-b986-4bdb-bc2d-420620af8e74); " +
		"1afc6b27bb61: requireNotAcknowledged hands a read its give-up ends back to its waits, requireStillPending and the forgery waits (dispatch://INFRA-8446/comment/9234293a-86a3-465c-8b0a-7cf0d8a7450e)"
	routeTestsCommits     = "0541325980f7; fdbf45dd607c; f91b96838092; dc9623f9b4fb"
	routeTestsAdaptations = "fdbf45dd607c: the no-wake and no-watch checks read only after the route's wake reports go out (plan-md v167 step 6); " +
		"f91b96838092: the test's comments and failure messages say only what it observes (plan-md v190 W4); " +
		"dc9623f9b4fb: the band paragraph says the test fails UNKNOWN before it sends a message the text it solves does not size (plan-md v190 W4)"
	forwardCommits              = "0541325980f7; 09146afdc9a8"
	forwardAdaptation           = "09146afdc9a8: the forward test reads the connection's subscriptions and the server's inbox list across the refused forwards, with the read floor raised to the give-up (plan-md v167 step 6)"
	windowRequestCommits        = "bbaa457fab1d; f91b96838092"
	windowRequestAdaptation     = "f91b96838092: the request reads its deadline again after the size read and answers ErrWindowDeadline when it passed (plan-md v190 W1)"
	windowRequestTestAdaptation = "f91b96838092: the test's comment and failure message say what it observes, a request that reached requestSubscribed, beside W1's cell that reads the account's subscription count (plan-md v190 W4)"
	windowSendCommits           = "09146afdc9a8; bbaa457fab1d; f91b96838092"
	windowSendAdaptations       = "bbaa457fab1d: the window's size read has a clock of its own (WithSizeCheckClock); " +
		"f91b96838092: a window's deadline outranks its size verdict: the send reads its deadline again after the size read (plan-md v190 W1)"
	everySendCommits    = "f91b96838092; dc9623f9b4fb"
	everySendAdaptation = "dc9623f9b4fb: W1's table gains the stored forward's no-subscribe cell, live-before-subscribe (plan-md v190 W1)"
)

func SeedCarried(items []Item) Table {
	table := Table{Header: ItemHeader}
	endLinks := map[string]string{"5701": "dispatch://INFRA-8446/comment/1698bca5-b449-4dfc-b4ec-8259029cb073", "5734": "dispatch://INFRA-8446/comment/c3284335-858b-4127-ae92-9f285b60a4e9", "5052": "dispatch://INFRA-8446/comment/007c3a30-eefc-4330-a1d1-8a63eb13a930", "5200": "dispatch://INFRA-8446/comment/16484497-4393-4fe1-96e8-f7290ed8e0b2"}
	first := func(r Record, group, commit, reason, symbol, test, control string) {
		r["group"], r["end"], r["mode"], r["adapt_commit"], r["reason"] = group, "1", "adapted", commit, reason
		r["ledger_symbol"] = symbol
		r["test"], r["control"] = test, control
	}
	other := func(r Record, group, end, commit, symbol string) {
		r["group"], r["end"], r["main_commit"], r["main_symbol"], r["link"] = group, end, commit, symbol, endLinks[r["pr"]]
	}
	const forwardReason = "main's checkEnvelopePayload after the connection wait, refusing only on an answered live-limit read"
	const routeTest = "TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline"
	const keepTest = "TestAPublishPastTheMaxPayloadToAnUnheldRoleIs413WhateverItsKeep"
	const requestTest = "TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait"
	const everySendTest = "TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext"
	const everySendReason = "W1's table asks a window's request on its pinned connection: the header sub-row is its `window-request` cell `headers-over-limit`, the spent-window row its cell `pinned-then-spent`, which wants `ErrWindowDeadline` without `ErrTooLarge`"
	const routeCommentsReason = "rewritten to what the row observes: the 413 is the caller's own whether main's `refuseTooLargeToPublish` or the send's `bus.ErrTooLarge` answers it, which the row does not tell apart"
	const notConnectedAndRefusalEnds = "dispatch://INFRA-8446/comment/4bdd42bb-fa57-4f43-86d4-62127b274fc9"
	const unheldItemsEnds = "dispatch://INFRA-8446/comment/8d622aea-980c-4cc3-b0e2-52da9bab2ee7"
	const sizeCheckPartsEnds = "dispatch://INFRA-8446/comment/facec08b-7423-4394-88d1-ca8a6d27c264"
	mainSizeTests := map[string][2]string{
		"TestAnEnvelopePastTheMaxPayloadIsRefusedBeforeItsContextIsRead": {"33b2d15a0860", "packages/envoy/internal/bus/publish_physical_payload_test.go#TestEnvelopePayloadRefusalUsesThePhysicalLimitBeforeCancellation"},
		"TestABoundOfZeroRefusesNothingForItsSize":                       {"1e3411a725aa", "packages/envoy/internal/bus/publish_too_large_test.go#TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt"},
		"TestEnvelopeRefusalJudgesThePayloadAgainstTheMaxPayload":        {"1e3411a725aa", "packages/envoy/internal/bus/publish_too_large_test.go#TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt"},
	}
	for _, item := range items {
		r := ItemRecord(item)
		r["symbol"] = item.File + "#" + item.Decl
		file := path.Base(item.File)
		switch item.PR {
		case "5052":
			third := file == "interest_key_refused_list_test.go" || file == "interest_read_routes_test.go" || file == "send_route_acceptance_test.go" || file == "write_routes_frozen_bus_test.go" || (file == "sender_stamp_test.go" && item.Hunk <= 2)
			switch {
			case third:
				other(r, "watchers-6095", "3", "220a3f1a890b", "")
			case file == "watcher_stop_test.go":
				other(r, "watcher-control", "5", "", "")
				r["link"] = "dispatch://INFRA-8446/comment/a9580b74-6f9c-4255-a8e5-41140573ace1"
			case file == "interest_record_unreadable_test.go":
				// Main no longer has the code these stops change: ff1c3cc0d88d deleted the file.
				other(r, "watchers-test-deleted-on-main", "2", "ff1c3cc0d88d", "packages/envoy/cmd/listener/interest_record_unreadable_test.go#absent")
				r["link"] = "dispatch://INFRA-8446/comment/8c062ef9-1a91-4173-b9f9-63bec039a104;dispatch://INFRA-8446/comment/352a565e-4261-4279-9851-853ad2c6f388"
			default:
				first(r, "watchers-carried", "6f399ccfdcae", "", "", "", "132")
			}
		case "5200":
			switch {
			case item.Hunk >= 4 && item.Hunk <= 6:
				other(r, "relay-6074", "3", "d4bc187ca1a1", "")
			case item.Hunk == 7 || strings.Contains(item.Decl, "untilTheDeadline") || strings.Contains(item.Decl, "connectPublisherUntilTheDeadline") || strings.Contains(item.Decl, "publishUntilAcknowledged"):
				other(r, "publisher-10394", "3", "5a468c2c944f", "packages/envoy/cmd/listener/rig_helpers_test.go:48")
				r["link"] = "dispatch://INFRA-8446/comment/9cda02b1-1860-4472-8b91-1317c59d4012"
			case item.Decl == "sessionStandIn.replyUntilTheDeadline", (item.Hunk == 9 || item.Hunk == 10) && relayWaitRE.MatchString(item.Text):
				// The row's publisher calls, collect and replyUntilTheDeadline: main's receive (#6074),
				// reply flush (#6173) and publisher bounds (#10394) fix the same waits at the same sites.
				switch {
				case item.Decl == "sessionStandIn.replyUntilTheDeadline":
					other(r, "relay-waits-main", "3", "760ef63cb327", "packages/envoy/cmd/listener/session_relay_test.go#sessionStandIn.reply")
				case strings.Contains(item.Text, "collect("):
					other(r, "relay-waits-main", "3", "d4bc187ca1a1", "packages/envoy/cmd/listener/session_relay_test.go#sessionStandIn.receive")
				case strings.Contains(item.Text, "ublish"):
					other(r, "relay-waits-main", "3", "5a468c2c944f", "packages/envoy/cmd/listener/rig_helpers_test.go:48")
				default:
					other(r, "relay-waits-main", "3", "760ef63cb327", "packages/envoy/cmd/listener/session_relay_test.go#sessionStandIn.reply")
				}
				r["link"] = unheldItemsEnds
			default:
				first(r, "consumer-read-reforge", consumerReadReforgeCommits, consumerReadReforgeReason, "packages/envoy/cmd/listener/session_relay_reply_session_test.go#TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt", "TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt", "5200-notfound;5200-reforge")
			}
		case "5734":
			switch {
			case file == "nats.go" && item.Hunk >= 6, file == "publish_size_before_context_test.go" && strings.Contains(item.Decl, "Forward"):
				first(r, "forward", "0541325980f7", forwardReason, "packages/envoy/internal/bus/nats.go#Client.startStoredForward", "TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow", "c5734-forward")
			case file == "nats.go":
				other(r, "envelope-size", "3", "33b2d15a0860", "packages/envoy/internal/bus/nats.go#checkEnvelopePayload")
			case file == "publish_size_before_context_test.go" && item.Decl == "TestAnEnvelopePastTheMaxPayloadIsRefusedBeforeItsContextIsRead" && contextTestForwardCase[fmt.Sprintf("%s %d", item.Kind, item.Ordinal)]:
				// The test's forward case, the forward of every window (:143-150, :165 at 26bc6a24),
				// is carried with the forward as its own test (c3284335).
				first(r, "forward", forwardCommits, "0541325980f7: "+forwardReason+"; "+forwardAdaptation, "packages/envoy/internal/bus/publish_physical_payload_test.go#TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow", "TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow", "c5734-forward")
			case file == "publish_size_before_context_test.go":
				other(r, "main-size-tests", "3", "33b2d15a0860", "")
				if held, ok := mainSizeTests[item.Decl]; ok {
					r["main_commit"], r["main_symbol"] = held[0], held[1]
				}
			case file == "oversized_before_wait_test.go":
				first(r, "route-tests", routeTestsCommits, "0541325980f7: live deadline and no-wake/no-watch checks read after wake reports; "+routeTestsAdaptations, "packages/envoy/cmd/listener/api_test.go#"+routeTest, routeTest, "c413-routes-api")
			case file == "send_route_acceptance_test.go":
				first(r, "route-comments", "f91b96838092", routeCommentsReason, "", "", "")
			default:
				other(r, "early-413", "3", "1e3411a725aa", "packages/envoy/cmd/listener/api.go#refuseTooLargeToPublish")
			}
		case "5701":
			switch {
			case strings.HasPrefix(item.File, "packages/daemon/"):
				other(r, "daemon-8728", "3", "3c51841b51ba", "")
				if item.Decl == "TestOutboxRoleMessageTheListenerRefusesForItsSizeIsFinishedByTheRun" {
					r["main_symbol"] = "packages/daemon/internal/daemon/outbox_test.go#TestEveryKindThatPublishesToARoleEndsOnTheListenersRefusal"
				}
			case file == "nats.go" && item.Hunk <= 7:
				other(r, "background-7065", "3", "811df53d5dc5", "")
			case file == "nats.go" && item.Hunk >= 18:
				first(r, "forward", "0541325980f7", forwardReason, "packages/envoy/internal/bus/nats.go#Client.startStoredForward", "TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow", "c5734-forward")
			case file == "nats.go" && item.Hunk == 14:
				first(r, "raw-write", "09146afdc9a8", "typed precondition header written by publishStoredRaw; checked after connForRequest and before sendStored", "packages/envoy/internal/bus/nats.go#Client.publishStoredRaw", "TestARawStoredWritePastThePhysicalLimitIsRefusedWhateverItsContext", "c5701-rawwrite")
			case file == "takeover.go":
				first(r, "raw-write", "09146afdc9a8", "typed precondition header written by publishStoredRaw; checked after connForRequest and before sendStored", "", "TestARawStoredWritePastThePhysicalLimitIsRefusedWhateverItsContext", "c5701-rawwrite")
			case file == "nats.go" && (item.Hunk == 15 || item.Hunk == 16), file == "payload_size.go":
				other(r, "cached-limit-refused", "5", "", "")
			case file == "nats.go":
				other(r, "message-envelope", "3", "33b2d15a0860", "packages/envoy/internal/bus/nats.go#Client.refused")
			case file == "async.go" && (item.Hunk == 1 || item.Hunk == 3 || item.Hunk == 4):
				first(r, "window-send", windowSendCommits, "09146afdc9a8: weigh headers on the pinned connection after pinToSend and read the deadline again before write; "+windowSendAdaptations, "packages/envoy/internal/bus/async.go#window.send", "TestAWindowSendPastThePhysicalLimitIsRefusedBeforeItsPublishStalls", "c5701-window")
			case file == "async.go" && item.Hunk == 6:
				first(r, "window-request", windowRequestCommits, "bbaa457fab1d: check w.checkPayload(msg) after pinToSend and before reply subscribe on the pinned connection, only on an answered live-limit read; "+windowRequestAdaptation, "packages/envoy/internal/bus/async.go#window.request", requestTest, "c5701-request")
			case file == "async.go":
				other(r, "message-envelope", "3", "33b2d15a0860", "packages/envoy/internal/bus/async.go#window.unsent")
			case file == "publish_too_large_test.go" && item.Hunk == 1:
				// The head holds the hunk's imports as it adds them; they have no reason of their own,
				// so MarkExactRows records them exact and the ledger writes no line for them.
				first(r, "imports-held", "", "", "", "", "")
			case file == "publish_too_large_test.go":
				const request = "a publish window's request"
				isRequest := item.Label == request || item.Row == request
				switch {
				case isRequest && (item.Kind == "subrow" || item.Table == "past"):
					first(r, "window-request-w1", everySendCommits, "f91b96838092: "+everySendReason+"; "+everySendAdaptation, "packages/envoy/internal/bus/every_send_payload_test.go#"+everySendTest, everySendTest, "")
					r["plant"] = "window-request-swap-deadline-5bc59d6c;window-request-swap-deadline-800700ad;claim-w1-plant-sizefirst"
					if item.Kind == "subrow" {
						r["plant"] = "window-request-drop-header-9f6cfcd7;window-request-drop-header-cf6e117a;claim-w1-plant-hdr"
					}
				case isRequest:
					first(r, "window-request", windowRequestCommits, "bbaa457fab1d: its row of hunk 57 comes with the request's main assertion; "+windowRequestTestAdaptation, "packages/envoy/internal/bus/window_size_check_test.go#"+requestTest, requestTest, "c5701-request")
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize" && item.NewLine >= 402 && item.NewLine <= 403:
					// The second assertion, checkSend on a client that knows no limit, is #5701's own
					// cached-limit form.
					other(r, "cached-limit-refused", "5", "", "")
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize" && item.NewLine >= 405 && item.NewLine <= 406:
					other(r, "not-connected-deadline", "3", "d47dbf052ac4", "packages/envoy/internal/bus/connect_background_test.go#TestAPublishBeforeTheFirstConnectionFailsWithinItsOwnDeadline")
					r["link"] = notConnectedAndRefusalEnds
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize" && item.NewLine >= 407 && item.NewLine <= 408:
					other(r, "not-connected-deadline", "3", "33b2d15a0860", "packages/envoy/internal/bus/nats.go#checkEnvelopePayload")
					r["link"] = notConnectedAndRefusalEnds
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize":
					other(r, "not-connected-8937", "3", "1e3411a725aa", "packages/envoy/internal/bus/publish_too_large_test.go#TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt")
					r["link"] = notConnectedAndRefusalEnds
				case item.Decl == "TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded" && !strings.Contains(item.Text, "rig.client.StartRequestStoredTo") && !strings.Contains(item.Text, "the size check's refusal of the same forward"):
					// The test's first half, nats.go's own refusal named ErrTooLarge with the size sent;
					// its second half, the client's check on its cached limit, stays with the cached-limit group.
					other(r, "refusal-name-33b2d15", "3", "33b2d15a0860", "packages/envoy/internal/bus/nats.go#Client.refused")
					r["link"] = notConnectedAndRefusalEnds
				default:
					other(r, "cached-limit-refused", "5", "", "")
				}
			case file == "size_check_lock_test.go" && strings.Contains(item.Decl, "Background"):
				other(r, "background-7065", "3", "811df53d5dc5", "packages/envoy/internal/bus/publisher_stalled_write_test.go#TestABackgroundInstallDoesNotWaitForAHeldHandshake")
			case file == "size_check_lock_test.go":
				other(r, "cached-limit-refused", "5", "", "")
			case file == "kept_expiry.go":
				other(r, "message-id-header", "2", "7142dd392c4e", "packages/envoy/internal/bus/nats.go#Client.publishStoredRaw")
				r["link"] = sizeCheckPartsEnds
			case file == "export_test.go" && item.Hunk == 1:
				other(r, "background-7065", "2", "811df53d5dc5", "")
			case file == "recovery.go", file == "export_test.go":
				other(r, "background-7065", "3", "811df53d5dc5", "")
			case file == "confirm.go":
				other(r, "message-envelope", "3", "33b2d15a0860", "")
			case file == "session_consumers.go", file == "session_consumers_test.go":
				other(r, "relay-frame-4194", "3", "1b58b7cd950", "")
				r["link"] = sizeCheckPartsEnds
			case file == "api_test.go":
				// Main deleted TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413 itself.
				other(r, "found-950-deleted-on-main", "2", "ff1c3cc0d88d", "packages/envoy/cmd/listener/api_test.go#file")
				r["link"] = "dispatch://INFRA-8446/comment/8c062ef9-1a91-4173-b9f9-63bec039a104"
			case file == "too_large_route_test.go":
				first(r, "route-tests", routeTestsCommits, "0541325980f7: live deadline and no-wake/no-watch checks read only after the route wake reports go out; spent-deadline rows carried adapted to R1, run with a live deadline; "+routeTestsAdaptations, "packages/envoy/cmd/listener/api_test.go#"+routeTest, routeTest, "c413-routes-api")
			case file == "role_keep_test.go":
				first(r, "route-tests", "0541325980f7", "live deadline and no-wake/no-watch checks read only after the route wake reports go out; spent-deadline rows carried adapted to R1, run with a live deadline", "packages/envoy/cmd/listener/role_keep_test.go#"+keepTest, keepTest, "c413-routes-keep")
			case file == "send_route_acceptance_test.go" && item.Hunk == 1:
				// The doc's added clause restates the code and claims what the row does not check: the
				// repository's AGENTS.md comment rule refuses it.
				other(r, "route-comments-refused", "5", "", "")
				r["link"] = unheldItemsEnds
			case file == "send_route_acceptance_test.go":
				first(r, "route-comments", "f91b96838092", routeCommentsReason, "", "", "")
			case file == "architecture.md" && item.Hunk == 3:
				first(r, "send-docs", "0541325980f7", "main's words name only the sends with checkEnvelopePayload and senderLimit.admit", "", "", "")
			default:
				other(r, "early-413", "3", "1e3411a725aa", "packages/envoy/cmd/listener/api.go#refuseTooLargeToPublish")
			}
		}
		if r["end"] == "5" && r["link"] == endLinks[item.PR] {
			r["link"] = endLinks[item.PR] + ";dispatch://INFRA-8446/spec#b-r-fix-at-cause@v21"
		}
		table.Rows = append(table.Rows, r)
	}
	return table
}
