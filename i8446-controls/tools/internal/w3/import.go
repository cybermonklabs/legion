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
var rowRE = regexp.MustCompile(`^- (found-rows-2-md|found-rows|rows-md) ([0-9]+)(?: and ([0-9]+))?`)
var pinRE = regexp.MustCompile("`((?:found-rows-archive-md|found-rows-2-md|found-rows-md|rows-md)@v[0-9]+:[0-9]+)`")

// mainFixRE is the phrase a row line names a fix on main with: the fixing pull request (with the
// train pull request that landed it, where its own was closed unmerged) and the merge commit,
// which is what c-rows-done reads at the head for a row that fix ends.
var mainFixRE = regexp.MustCompile("fixed on `main` by (#[0-9]+(?:, landed by #[0-9]+)?) \\(merge commit `([0-9a-f]{12,40})`\\)")

// carriedSeparateRE is the phrase found-rows-2-md 24's line names its separate pull request with.
var carriedSeparateRE = regexp.MustCompile("carried, not ended, by this issue's separate pull request (https://github\\.com/cybermonklabs/legion/pull/[0-9]+) at its (?:current|final) head `([0-9a-f]{40})`")
var owedRE = regexp.MustCompile(`evidence owed \(([a-z0-9-]+)\)`)

// rowPassRE is the result clause a row line may give after its evidence link: a check's standing
// pass, by the first 8 characters of its result id, at a head ("c-found-rows-md-761 pass 1bfec80d
// at 6a315487f1e9"), with the parenthesis after it that names the versions the pass is judged under.
var rowPassRE = regexp.MustCompile(`c-[a-z0-9-]+ pass [0-9a-f]{8} at [0-9a-f]{12}(?: \([^)]*\))?`)
var reviewRE = regexp.MustCompile(`^- #(5701|5734) review ([0-9]+) (item [0-9]+|request [0-9]+|blocking [0-9]+|minor [0-9]+|note after item [0-9]+)`)
var threadRE = regexp.MustCompile("^- #(5701|5734) thread .*`(PRRT_[A-Za-z0-9_-]+)`")
var generatedRowRE = regexp.MustCompile("^- ([0-9]+) at `")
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

// rowEvidence is a row line's evidence: its first link to an evidence comment, on INFRA-7852 or, for
// a fix on main, on this issue, that the line gives as its evidence ("evidence dispatch://..."),
// with the result clause the line gives (rowPassRE) after it, so the ledger keeps both. A control
// record the line only cites is no evidence.
func rowEvidence(line string) string {
	m := rowEvidenceRE.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	if pass := rowPassRE.FindString(line); pass != "" {
		return m[1] + "; " + pass
	}
	return m[1]
}

var rowEvidenceRE = regexp.MustCompile(`evidence (dispatch://INFRA-(?:7852|8446)/comment/[^\s),;]+)`)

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
		case carriedSeparateRE.MatchString(line):
			row["end"] = CarriedSeparate
		case strings.Contains(line, "R2’s second end") || strings.Contains(line, "R2's second end"):
			row["end"] = "2"
		default:
			row["end"] = "1"
		}
		row["evidence"] = rowEvidence(line)
		written := row["evidence"]
		if m := carriedSeparateRE.FindStringSubmatch(line); m != nil {
			row["fix_prs"], row["fix_commits"] = m[1], m[2]
			row["evidence"] = fmt.Sprintf("%s at its head `%s`", m[1], m[2][:12])
		}
		var prs, commits []string
		for _, m := range mainFixRE.FindAllStringSubmatch(line, -1) {
			prs, commits = append(prs, m[1]), append(commits, m[2])
		}
		if len(prs) > 0 {
			row["fix_prs"], row["fix_commits"] = strings.Join(prs, ";"), strings.Join(commits, ";")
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

const renamedWatcherReason = "Main moved these helpers' bodies into helpers the old names reach: `setupSessionsTest` to `setupSessionsTestAt`, `newListenerDeliveryHarness` to `newListenerDeliveryHarnessAt`, `trailingListeners` to `trailingListenersOn`, `newBrokerRig` to `newBrokerRigWith`, `claimRoleBeyondTheSessionCache` to `claimRoleBeyondTheSessionCacheOn`, `stalledSessionsRig` to `stalledSessionsRigOn`, and renamed `TestRunSelfHealthMonitor_RestartsWithoutItsRoleBucket` to `TestRunSelfHealthMonitor_LeavesAMissingRoleBucketToTheOperator` in `5b6049e02aef` (#6699); the hunks' lines are in those"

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

// refusedCommentsEnd is the comment on INFRA-8446 that ends each hunk holding a comment item a
// person's answered decision refuses (dispatch://INFRA-3570/comment/333376da-cccf-4154-a532-ebf31669adc3)
// line by line, so each such item ends by R3's fifth end with it as its link.
var refusedCommentsEnd = "dispatch://INFRA-8446/comment/467dd024-e8df-4bd1-afbd-1d1eae188204"

// The second end of the row 1011 comment hunks: main held #5701's text of them at #8530's merge
// and removed it later, and main lacks the old comment both hunks delete (the architect's ruling).
const (
	route1011Main   = "9ef6b6aa90f8"
	route1011Symbol = "packages/envoy/cmd/listener/send_route_acceptance_test.go#TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish"
	route1011Ruling = "dispatch://INFRA-8446/comment/bde7e76d-cd89-4d57-b4e7-2cdf7ede8a6a"
)

// RefuseRemovedComments ends the first-end comment items the head no longer holds. The row 1011
// comment hunks end by R3's second end at #8530's merge, except #5734's added comment, whose text
// main never held. Every other comment item whose text the head no longer holds anywhere in its
// file ends by R3's fifth end: the person's decision removed the comments the pull request added,
// and no adaptation holds them. A comment item the head still holds keeps its end.
func RefuseRemovedComments(repo *Repository, head string, items []Item, table *Table) {
	byID := map[string]Item{}
	for _, item := range items {
		byID[item.ID] = item
	}
	reset := func(row Record) {
		for _, key := range []string{"symbol", "mode", "adapt_commit", "reason", "ledger_symbol", "test", "plant", "control", "main_commit", "main_symbol", "run"} {
			row[key] = ""
		}
	}
	for _, row := range table.Rows {
		it, ok := byID[row["id"]]
		if !ok || row["end"] != "1" || (it.Kind != "comment" && it.Kind != "comment-") {
			continue
		}
		if row["group"] == "route-comments-1011" && (it.PR == "5701" || it.Deleted) {
			reset(row)
			row["end"], row["main_commit"], row["main_symbol"], row["link"] = "2", route1011Main, route1011Symbol, route1011Ruling
			continue
		}
		if it.Deleted || len(TextHomes(repo, head, it.File, it)) > 0 {
			continue
		}
		reset(row)
		row["end"], row["link"] = "5", refusedCommentsEnd
	}
}

// The adapting commits of the groups whose items later commits changed again since their first
// adaptation, separated as Fields reads them, and each later commit's reason, with the ruling or
// plan step it follows. Ruling d2a4003e's class fix changes no line of the #5200 consumer-read
// group's file, so that group names the commits that did.
const (
	consumerReadReforgeCommits = "f18be9336aef; ba43c99a2b8d; 3bd920b6ae84; 3ff23a98de64; 1afc6b27bb61; d5f52c67f60b"
	consumerReadReforgeReason  = "f18be9336aef: the consumer read takes ErrSessionConsumerNotFound and the re-forge reads the newest frame (main's testwait.Until form); " +
		"ba43c99a2b8d: the final wait reads an expired context as not yet done; " +
		"3bd920b6ae84: the comment before epoch 2 and the late-frame messages say only what the test observes, dropping #5200's account of the restart at the ack floor and the resend; " +
		"3ff23a98de64: a read failing at the give-up ends its wait as the give-up (ruling 665e1675); " +
		"1afc6b27bb61: requireNotAcknowledged hands such a read back to its waits (ruling 9234293a); " +
		"d5f52c67f60b: #8544's bus.RelayReply* names (decision c381662a)"
	routeTestsCommits     = "0541325980f7; fdbf45dd607c; f91b96838092; dc9623f9b4fb"
	routeTestsAdaptations = "fdbf45dd607c: no-wake and no-watch checks read after the wake reports (plan v167 step 6); " +
		"f91b96838092, dc9623f9b4fb: comments and messages say what the test observes (plan v190 W4)"
	forwardCommits              = "0541325980f7; 09146afdc9a8"
	forwardAdaptation           = "09146afdc9a8: the test reads subscriptions and inboxes across the refused forwards (plan v167 step 6)"
	windowRequestCommits        = "bbaa457fab1d; f91b96838092"
	windowRequestAdaptation     = "f91b96838092: the deadline is read again after the size read (plan v190 W1)"
	windowRequestTestAdaptation = "f91b96838092: the comment and message say what the test observes (plan v190 W4)"
	windowSendCommits           = "09146afdc9a8; bbaa457fab1d; f91b96838092"
	windowSendAdaptations       = "bbaa457fab1d: the size read's own clock; f91b96838092: the deadline is read again after the size read (plan v190 W1)"
	everySendCommits            = "f91b96838092; dc9623f9b4fb"
	keepTestsCommits            = "0541325980f7; fdbf45dd607c; f91b96838092"
	keepTestsAdaptations        = "0541325980f7: carried with a live deadline, spent-deadline rows adapted to R1; " +
		"fdbf45dd607c, f91b96838092: the doc comment says what the watch and the control show (plan v167 step 6, v190 W4)"
	everySendAdaptation = "dc9623f9b4fb: the stored forward's no-subscribe cell (plan v190 W1)"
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
	// main's #8530 lands #5701's size check in main's own form, so each hunk of #5701 and #5734 whose
	// path it holds ends by R3's second end at its merge (the architect's ruling).
	const merge8530, ruling8530 = "9ef6b6aa90f8", "dispatch://INFRA-8446/comment/2309c541-66ea-492e-befb-9108551e2c3c"
	held8530 := func(r Record, group, symbol string) {
		other(r, group, "2", merge8530, symbol)
		r["link"] = ruling8530
	}
	const busEverySend = "packages/envoy/internal/bus/publish_too_large_test.go#TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext"
	const routeFile = "packages/envoy/cmd/listener/too_large_route_test.go#TestAMessageNATSCannotTakeWholeIs413BeforeTheRouteDoesAnyBusWork"
	const routeTest = "TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline"
	const keepTest = "TestAPublishPastTheMaxPayloadToAnUnheldRoleIs413WhateverItsKeep"
	const requestTest = "TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait"
	const everySendTest = "TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext"
	const everySendReason = "W1's table asks the window's request on its pinned connection: its cells `headers-over-limit` and `pinned-then-spent`, the latter wanting `ErrWindowDeadline` without `ErrTooLarge`"
	// Row 1011's oversized-send comment: main's merge took main's text, which claims more than the
	// row observes, and the F1 commit writes it again in main's names (R3's first end, adapted).
	const routeCommentsCommit, routeCommentsTest = "439eb32d3632", "TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish"
	const routeCommentsReason = "rewritten to what the row observes: the caller's own 413, whether main's `refuseTooLargeToPublish` or the send's `bus.ErrTooLarge` answers it"
	const notConnectedAndRefusalEnds = "dispatch://INFRA-8446/comment/4bdd42bb-fa57-4f43-86d4-62127b274fc9"
	const unheldItemsEnds = "dispatch://INFRA-8446/comment/8d622aea-980c-4cc3-b0e2-52da9bab2ee7"
	const sizeCheckPartsEnds = "dispatch://INFRA-8446/comment/facec08b-7423-4394-88d1-ca8a6d27c264"
	backgroundImports := map[string]bool{`import:"sync"`: true, `import:"github.com/nats-io/nats.go"`: true, `import:"github.com/sjawhar/envoy/internal/testwait"`: true}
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
				other(r, "publisher-10394", "3", "5a468c2c944f", "packages/envoy/cmd/listener/rig_helpers_test.go#eventPublisherBounds")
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
				held8530(r, "forward-8530", "packages/envoy/internal/bus/nats.go#Client.startStoredForward")
			case file == "nats.go":
				other(r, "envelope-size", "3", merge8530, "packages/envoy/internal/bus/payload_size.go#Client.checkSend")
			case file == "publish_size_before_context_test.go" && item.Decl == "TestAnEnvelopePastTheMaxPayloadIsRefusedBeforeItsContextIsRead" && contextTestForwardCase[fmt.Sprintf("%s %d", item.Kind, item.Ordinal)]:
				held8530(r, "forward-8530", busEverySend)
			case file == "publish_size_before_context_test.go":
				other(r, "main-size-tests", "3", "33b2d15a0860", "")
				if held, ok := mainSizeTests[item.Decl]; ok {
					r["main_commit"], r["main_symbol"] = held[0], held[1]
				}
			case file == "oversized_before_wait_test.go":
				held8530(r, "route-tests-8530", routeFile)
			case file == "send_route_acceptance_test.go":
				first(r, "route-comments-1011", routeCommentsCommit, routeCommentsReason, "packages/envoy/cmd/listener/send_route_acceptance_test.go#"+item.Decl, routeCommentsTest, "")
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
				held8530(r, "forward-8530", "packages/envoy/internal/bus/nats.go#Client.startStoredForward")
			case file == "nats.go" && item.Hunk == 14:
				held8530(r, "raw-write-8530", "packages/envoy/internal/bus/nats.go#Client.publishStoredRaw")
			case file == "takeover.go":
				held8530(r, "raw-write-8530", "packages/envoy/internal/bus/takeover.go#"+item.Decl)
			case file == "nats.go" && (item.Hunk == 15 || item.Hunk == 16), file == "payload_size.go":
				held8530(r, "size-check-8530", "packages/envoy/internal/bus/payload_size.go#Client.checkSend")
			case file == "nats.go":
				other(r, "message-envelope", "3", merge8530, "packages/envoy/internal/bus/payload_size.go#Client.refused")
			case file == "async.go" && (item.Hunk == 1 || item.Hunk == 3 || item.Hunk == 4):
				held8530(r, "window-8530", "packages/envoy/internal/bus/async.go#window.send")
			case file == "async.go" && item.Hunk == 6:
				held8530(r, "window-8530", "packages/envoy/internal/bus/async.go#window.request")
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
				case isRequest:
					held8530(r, "every-send-8530", busEverySend)
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize" && item.NewLine >= 402 && item.NewLine <= 403:
					held8530(r, "every-send-8530", "packages/envoy/internal/bus/publish_too_large_test.go#TestAClientThatHasNotConnectedRefusesNoMessageForItsSize")
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize" && item.NewLine >= 405 && item.NewLine <= 406:
					other(r, "not-connected-deadline", "3", "d47dbf052ac4", "packages/envoy/internal/bus/connect_background_test.go#TestAPublishBeforeTheFirstConnectionFailsWithinItsOwnDeadline")
					r["link"] = notConnectedAndRefusalEnds
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize" && item.NewLine >= 407 && item.NewLine <= 408:
					other(r, "not-connected-deadline", "3", merge8530, "packages/envoy/internal/bus/payload_size.go#Client.checkSend")
					r["link"] = notConnectedAndRefusalEnds
				case item.Decl == "TestAClientThatHasNotConnectedRefusesNoMessageForItsSize":
					other(r, "not-connected-8937", "3", "1e3411a725aa", "packages/envoy/internal/bus/publish_too_large_test.go#TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt")
					r["link"] = notConnectedAndRefusalEnds
				case item.Decl == "TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded" && !strings.Contains(item.Text, "rig.client.StartRequestStoredTo") && !strings.Contains(item.Text, "the size check's refusal of the same forward"):
					// The test's first half, nats.go's own refusal named ErrTooLarge with the size sent;
					// its second half, the client's check on its cached limit, stays with the cached-limit group.
					other(r, "refusal-name-8530", "3", merge8530, "packages/envoy/internal/bus/payload_size.go#Client.refused")
					r["link"] = notConnectedAndRefusalEnds
				default:
					held8530(r, "every-send-8530", "packages/envoy/internal/bus/publish_too_large_test.go#"+item.Decl)
				}
			case file == "size_check_lock_test.go" && backgroundImports[item.Decl]:
				// Imports only #5701's background-start test used: main's file holds that test's
				// replacement elsewhere and imports none of them.
				other(r, "background-7065", "3", "811df53d5dc5", "")
			case file == "size_check_lock_test.go" && strings.Contains(item.Decl, "Background"):
				other(r, "background-7065", "3", "811df53d5dc5", "packages/envoy/internal/bus/publisher_stalled_write_test.go#TestABackgroundInstallDoesNotWaitForAHeldHandshake")
			case file == "size_check_lock_test.go":
				held8530(r, "size-check-8530", "packages/envoy/internal/bus/size_check_lock_test.go#"+item.Decl)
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
				held8530(r, "route-tests-8530", "packages/envoy/cmd/listener/too_large_route_test.go#"+item.Decl)
			case file == "role_keep_test.go":
				held8530(r, "route-tests-8530", "packages/envoy/cmd/listener/role_keep_test.go#"+item.Decl)
			case file == "send_route_acceptance_test.go" && item.Hunk == 1:
				// The test's doc comment: main's #8530 holds its words (ruling 2309c541, point 2). A doc
				// comment is outside its declaration's text, so the file is what holds it.
				held8530(r, "route-doc-8530", "packages/envoy/cmd/listener/send_route_acceptance_test.go#file")
			case file == "send_route_acceptance_test.go":
				first(r, "route-comments-1011", routeCommentsCommit, routeCommentsReason, "packages/envoy/cmd/listener/send_route_acceptance_test.go#"+item.Decl, routeCommentsTest, "")
			case file == "architecture.md" && item.Hunk == 3:
				held8530(r, "send-docs-8530", "packages/envoy/docs/architecture.md#file")
			case file == "pr5701-413-before-the-bus.yaml":
				held8530(r, "fragment-8530", "packages/envoy/.changes/unreleased/pr5701-413-before-the-bus.yaml#document")
				r["reason"] = "#8530 added #5701's fragment to `main` in its own words, whose last paragraph states every send's size check, the webhook's `422` and the window's deadline read first; " +
					"this supersedes the absence of #5701's fragment that dispatch://INFRA-8446/comment/7b3e9628-e434-4bd5-a841-f6a45007e15d, " +
					"dispatch://INFRA-8446/comment/abbd3f4b-4a1c-4cc9-8ac6-713ec06d3717 and dispatch://INFRA-8446/comment/12ff7fe7-1d4e-4870-a150-5068f79af9ee read at `main` `e8ac44b36f9b`, before #8530"
			default:
				other(r, "early-413", "3", "1e3411a725aa", "packages/envoy/cmd/listener/api.go#refuseTooLargeToPublish")
			}
		}
		if r["end"] == "5" && r["link"] == endLinks[item.PR] {
			r["link"] = endLinks[item.PR] + ";dispatch://INFRA-8446/spec#b-r-fix-at-cause@v36"
		}
		table.Rows = append(table.Rows, r)
	}
	return table
}

// MoveHeldSince8530 gives R3's second end at #8530's merge to each item that SeedCarried ends by the
// third, other lines on main, but whose own text main holds exactly at mainSHA and did not hold
// before #8530: main took #5701's lines there, so they end where main holds them (spec v38's
// Design, ruling 2309c541 point 2), not where main's earlier lines fixed the same fault.
func MoveHeldSince8530(repo *Repository, mainSHA string, items []Item, table *Table) {
	const merge8530, ruling8530 = "9ef6b6aa90f8", "dispatch://INFRA-8446/comment/2309c541-66ea-492e-befb-9108551e2c3c"
	byID := map[string]Item{}
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, row := range table.Rows {
		item, ok := byID[row["id"]]
		if !ok || row["end"] != "3" || item.Deleted {
			continue
		}
		if held, err := itemExact(repo, mainSHA, row["symbol"], item); err != nil || !held {
			continue
		}
		if before, err := itemExact(repo, merge8530+"^", row["symbol"], item); err == nil && before {
			continue
		}
		row["end"], row["main_commit"], row["main_symbol"], row["link"] = "2", merge8530, row["symbol"], ruling8530
	}
}
