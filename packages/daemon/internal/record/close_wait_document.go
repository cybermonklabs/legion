package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CloseWaitDocumentName is the name of the issue's Dispatch document that says what its close
// waits for, and CloseWaitDocumentSlug the slug Dispatch files it under, which a read of the
// document names. No mechanism shares a value between this module and Dispatch's, so the slug
// changes with Dispatch's rule of a name's slug.
const (
	CloseWaitDocumentName = "close-wait.md"
	CloseWaitDocumentSlug = "close-wait-md"
)

// StoredWait is what an issue's close waits for, as the workflow stores it on the issue's row
// (issues.close_wait, Issue.CloseWait) at the entry into verifying and again whenever an item
// comes, goes or changes its state, and as close-wait.md renders it (CloseWaitDocument). Since
// when the issue waits is the row's own column (Issue.CloseWaitSince), so it is not kept here
// twice. Each item says since when it stands. Entered is the time of the issue's newest entry
// into verifying or into its generation (the start or the end of a next change, the store
// migration's one stamp at the upgrade), after which alone a read of the checks
// counts, and EnteredGeneration the generation it was stamped in: a read counts only where both are
// the issue's own (record.CloseFacts' freshAnswer). The migration stamps each issue whose close or
// next change waited before this release, which named no generation.
// UnlistedTold is each approved check Dispatch's answer did not list that the owner was told of
// (record.CloseWait.Told), so each is told once while it stays missing. Ended is the change that
// ended last: like Withdrawn, the wait keeps it until a version Dispatch took has said it.
// Withdrawn is each reported defect or request the owning architect withdrew, with the reason, that
// no version Dispatch took has said yet: the one builder of a wait carries both (workflow's
// waitOf), so every writer of the wait keeps them, the entry into verifying included, and the row
// that uploads a version holding them takes exactly those out after the upload
// (Store.ClearWaitShown), which is what says each once.
// Closed is when the issue closed, set in the last version only.
//
// A report of a defect in retro or merging (workflow's defectReport) stores the wait as well, so
// close-wait.md names the defect before the merge: there the wait holds the reported defects, and
// whatever an earlier entry into verifying left.
type StoredWait struct {
	Entered           time.Time         `json:"entered"`
	EnteredGeneration uint64            `json:"enteredGeneration,omitempty"`
	UnlistedTold      []string          `json:"unlistedTold,omitempty"`
	Checks            []WaitCheck       `json:"checks,omitempty"`
	Production        *WaitProduction   `json:"production,omitempty"`
	ProductionChecks  []WaitProduction  `json:"productionChecks,omitempty"`
	Beneath           []WaitIssue       `json:"beneath,omitempty"`
	OpenChildren      []WaitIssue       `json:"openChildren,omitempty"`
	PullRequests      []WaitPullRequest `json:"pullRequests,omitempty"`
	Defects           []WaitReason      `json:"defects,omitempty"`
	NextChange        *WaitChange       `json:"nextChange,omitempty"`
	Unread            *WaitUnread       `json:"unread,omitempty"`
	Unapproved        *WaitUnapproved   `json:"unapproved,omitempty"`
	// Unlisted names each check of the approved Verification document that Dispatch's answer lists
	// no check of (record.CloseWait.Unlisted). close-wait.md writes it under the Checks heading, so
	// a reader of an earlier release meets no section it does not know.
	Unlisted  *WaitUnapproved  `json:"unlisted,omitempty"`
	Ended     *WaitChangeEnd   `json:"ended,omitempty"`
	Withdrawn []WaitWithdrawal `json:"withdrawn,omitempty"`
	Closed    *time.Time       `json:"closed,omitempty"`
	// Failed keeps, from the first failed read in a row, when that read began, whether the read it
	// replaced counted, and the terms only a read gives as the wait showed them, each with its
	// since. close-wait.md does not render it.
	Failed *WaitFailed `json:"failed,omitempty"`
	// VerificationArtifactID is the issue's Verification document while its newest read failed: the
	// one a failed read learned from Dispatch's results, else the one the answered read it replaced
	// named. A failed read stores no answer to name it, and a version or an approval of that
	// document asks a read only where the document is known (workflow's verificationChanged); a
	// read that answers names it itself, and the wait drops it. close-wait.md does not render it.
	VerificationArtifactID string `json:"verificationArtifactId,omitempty"`
	// Stacked keeps the child's own merge into another issue's branch. A next change can
	// clear that merge's row without replacing the merge that still needs proof.
	Stacked *WaitMerge `json:"stacked,omitempty"`
	// Carried keeps the merge a read proved carries the child's own stacked merge, even if
	// the carrier's row is cleared later. close-wait.md does not render it.
	Carried *WaitCarried `json:"carried,omitempty"`
}

// WaitMerge has the same fields and order as Merge, with JSON names for the stored wait
// and close read formats, so it can be converted directly to or from Merge.
type WaitMerge struct {
	Number   int       `json:"number"`
	Head     string    `json:"head,omitempty"`
	SHA      string    `json:"merge"`
	Base     string    `json:"base"`
	Repo     string    `json:"repo"`
	MergedAt time.Time `json:"mergedAt"`
}

// Merge returns the snapshot in the record and close judge's form.
func (m WaitMerge) Merge() Merge { return Merge(m) }

// WaitCarried names a merge that a read proved contains the child's stacked merge.
// Since is set when the workflow first keeps the proof.
type WaitCarried struct {
	WaitMerge
	Holds string    `json:"holds"`
	Since time.Time `json:"since,omitzero"`
}

// PullRequest is the merged pull request this snapshot names, even if its row has been cleared.
func (m WaitMerge) PullRequest() PullRequest {
	return PullRequest{Repo: m.Repo, Number: m.Number, HeadSHA: m.Head, MergeSHA: m.SHA, Base: m.Base, MergedAt: m.MergedAt,
		State: PullRequestMerged}
}

// Carries tests whether the proof names a containing pull request and the given child's merge.
// An empty snapshot or proof for an earlier merge does not satisfy the wait.
func (c WaitCarried) Carries(merge string) bool {
	return c.Number > 0 && sameCommit(c.Holds, merge)
}

// ProductionHolds lists the displayed production terms. The singular term carries OpenedAt
// exactly when waitOf copied an item from the list, so do not display that copy twice.
// An old wait has only a singular term without OpenedAt.
func (w StoredWait) ProductionHolds() []WaitProduction {
	if w.Production == nil || w.Production.OpenedAt != nil {
		return w.ProductionChecks
	}
	return append([]WaitProduction{*w.Production}, w.ProductionChecks...)
}

// WaitCheck is one check of the issue's Verification document whose state is not a pass: its
// block id, its `when`, and Dispatch's answer and reason for it (dispatch.PassStands).
type WaitCheck struct {
	ID     string    `json:"id"`
	When   string    `json:"when"`
	Answer string    `json:"answer"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
}

// WaitProduction is a production check holding the close: its state, generation, merge commit
// and opening, and either its outcome or the time of its next look.
type WaitProduction struct {
	State      string       `json:"state"`
	Generation uint64       `json:"generation"`
	MergeSHA   string       `json:"merge,omitempty"`
	OpenedAt   *time.Time   `json:"openedAt,omitempty"`
	Outcome    CheckOutcome `json:"outcome,omitempty"`
	NextLookAt *time.Time   `json:"nextLookAt,omitempty"`
	Since      time.Time    `json:"since"`
}

// WaitIssue is an issue the close waits for: one beneath it in the workflow, or a child Dispatch
// holds open, with its status.
type WaitIssue struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

// WaitPullRequest is a pull request of the issue's set that holds its close (HeldPullRequest): its
// repository and number, as the issue's link names it, and why it holds the close.
type WaitPullRequest struct {
	Repo   string          `json:"repo"`
	Number int             `json:"number"`
	Hold   PullRequestHold `json:"hold"`
	Since  time.Time       `json:"since"`
}

// WaitReason is one reason of a next change, or a reported defect that holds the close: its id,
// its kind, its text, the check it is about, where it names one, and, for a reported defect, the
// role that reported it and the head of the pull request it saw the defect at.
type WaitReason struct {
	ID    int64      `json:"id"`
	Kind  DefectKind `json:"kind"`
	Text  string     `json:"text"`
	Check string     `json:"check,omitempty"`
	Role  claim.Role `json:"role,omitempty"`
	Head  string     `json:"head,omitempty"`
	Since time.Time  `json:"since"`
}

// WaitWithdrawal is a reported defect or a request for new work the owning architect withdrew
// (withdraw_defect): its id, its kind (empty for a defect, which a release before the field
// wrote), its text, the withdrawal's reason and when it was made. close-wait.md names a request
// as a request, never as a defect.
type WaitWithdrawal struct {
	ID     int64      `json:"id"`
	Kind   DefectKind `json:"kind,omitempty"`
	Text   string     `json:"text"`
	Reason string     `json:"reason"`
	At     time.Time  `json:"at"`
}

// WaitChange is the next change of the issue that is open: its generation and each reason it
// carries.
type WaitChange struct {
	Generation uint64       `json:"generation"`
	Reasons    []WaitReason `json:"reasons"`
	Since      time.Time    `json:"since"`
}

// WaitUnread says the newest read of Dispatch's states does not count, and why: no read yet, a
// failed read, a read before the newest entry into verifying, or a read that names another merge.
type WaitUnread struct {
	Cause string    `json:"cause"`
	Since time.Time `json:"since"`
}

// WaitUnapproved names each check removed or reworded since the approved version of the
// Verification document, which a person must approve.
type WaitUnapproved struct {
	Checks []string  `json:"checks"`
	Since  time.Time `json:"since"`
}

// WaitFailed is what the first failed read in a row keeps (StoredWait.Failed): when it began
// (ReadAt), and the terms only a read gives as the wait before it showed them (its checks, open
// children, unapproved set, unlisted checks and Unread), so each term keeps its since across failed
// reads. Counted says that the read the first failure replaced counted as CloseWaitOf counts a read
// (CloseFacts.ReadCounts), whether or not each check's basis names the newest merge. Only then does
// that one failed read show the kept terms whole.
type WaitFailed struct {
	ReadAt       time.Time       `json:"readAt"`
	Checks       []WaitCheck     `json:"checks,omitempty"`
	OpenChildren []WaitIssue     `json:"openChildren,omitempty"`
	Unapproved   *WaitUnapproved `json:"unapproved,omitempty"`
	Unlisted     *WaitUnapproved `json:"unlisted,omitempty"`
	Unread       *WaitUnread     `json:"unread,omitempty"`
	Counted      bool            `json:"counted,omitempty"`
}

// WaitChangeEnd is a next change that ended, and how: merged as its pull request (PullRequest is
// its number), or ended with no pull request (PullRequest is 0).
type WaitChangeEnd struct {
	Generation  uint64    `json:"generation"`
	PullRequest int       `json:"pullRequest,omitempty"`
	At          time.Time `json:"at"`
}

// ErrNoStoredWait is CloseWaitDocument's answer for an issue whose row holds no stored wait.
var ErrNoStoredWait = errors.New("the issue holds no stored wait")

// The `##` headings of close-wait.md, each written after headingMark on a line of its own:
// CloseWaitDocument writes them and ParseCloseWaitDocument reads them, so the two share each name.
const (
	headingMark              = "## "
	endedHeading             = "The change that ended"
	withdrawnDefectsHeading  = "Withdrawn defects"
	withdrawnRequestsHeading = "Withdrawn requests"
	closedHeading            = "Closed"
	unreadHeading            = "Unread"
	unapprovedHeading        = "Unapproved"
	checksHeading            = "Checks"
	productionHeading        = "Production check"
	beneathHeading           = "Issues beneath"
	openChildrenHeading      = "Open children"
	pullRequestsHeading      = "Pull requests"
	reportedDefectsHeading   = "Reported defects"
	nextChangeHeading        = "Next change"
)

// closeWaitHeadings is every heading CloseWaitDocument writes, in the order it writes them.
var closeWaitHeadings = []string{endedHeading, withdrawnDefectsHeading, withdrawnRequestsHeading, closedHeading,
	unreadHeading, unapprovedHeading, checksHeading, productionHeading, beneathHeading, openChildrenHeading,
	pullRequestsHeading, reportedDefectsHeading, nextChangeHeading}

// withdrawnSection is the kind and the heading of one of the two sections of withdrawals: the
// requests for new work, under "Withdrawn requests", where requests is set, and the reported
// defects, under "Withdrawn defects", otherwise. The renderer writes each kind under its heading
// (writeWithdrawn) and the parser reads the kind of the heading (withdrawalOf).
func withdrawnSection(requests bool) (DefectKind, string) {
	if requests {
		return DefectKindRequest, withdrawnRequestsHeading
	}
	return DefectKindDefect, withdrawnDefectsHeading
}

// The forms of the lines of close-wait.md that ParseCloseWaitDocument reads, as CloseWaitDocument
// writes them with fmt, and the parser makes its patterns of them (linePattern): the end of a change
// merged or ended with no pull request, the open change, the head of an item of a reason (with the
// check it is about after it, where it names one), and a withdrawal with the line that opens what
// the withdrawn item said. Each %s of a time is waitTime's, in waitTimeLayout.
const (
	mergedLineForm    = "Change %d merged as pull request #%d at %s."
	endedLineForm     = "Change %d ended with no pull request at %s."
	openLineForm      = "Change %d is open since %s. It carries these reasons:"
	reasonLineForm    = itemMark + "%s %d"
	reasonCheckForm   = " about %s"
	withdrawnLineForm = itemMark + "%s %d, withdrawn at %s, because:"
	withdrawnTextForm = itemIndent + "The %s was:"
)

// itemMark opens an item of a list, itemIndent is the margin of a line under an item, and
// codeIndent the four spaces past that margin that make each line of writeAgentText's block a line
// of an indented code block.
const (
	itemMark   = "- "
	itemIndent = "  "
	codeIndent = "    "
)

// waitTimeLayout is a moment as close-wait.md writes it (waitTime): UTC, to the second.
const waitTimeLayout = "2006-01-02 15:04:05 UTC"

// CloseWaitDocument renders the stored wait of issue (Issue.CloseWait) as the markdown of its
// document close-wait.md: since when the issue waits, then each item with its state and since
// when it stands, or that the issue closed, and when. It reads the record as it is handed, so the
// close_wait_publish row renders the wait the record holds when the row runs.
func CloseWaitDocument(issue Issue) (string, error) {
	if len(issue.CloseWait) == 0 {
		return "", fmt.Errorf("render close-wait.md of %s: %w", issue.Key, ErrNoStoredWait)
	}
	var wait StoredWait
	if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
		return "", fmt.Errorf("render close-wait.md of %s: decode its stored wait: %w", issue.Key, err)
	}
	var doc strings.Builder
	fmt.Fprintf(&doc, "# What the close of %s waits for\n\n", issue.Key)
	if issue.CloseWaitSince != nil {
		fmt.Fprintf(&doc, "%s waits since %s.\n", issue.Key, waitTime(*issue.CloseWaitSince))
	}
	if !wait.Entered.IsZero() {
		fmt.Fprintf(&doc, "It entered verifying at %s.\n", waitTime(wait.Entered))
	}
	if wait.Ended != nil {
		writeHeading(&doc, endedHeading)
		if wait.Ended.PullRequest != 0 {
			fmt.Fprintf(&doc, mergedLineForm+"\n", wait.Ended.Generation, wait.Ended.PullRequest, waitTime(wait.Ended.At))
		} else {
			fmt.Fprintf(&doc, endedLineForm+"\n", wait.Ended.Generation, waitTime(wait.Ended.At))
		}
	}
	writeWithdrawn(&doc, wait.Withdrawn, false)
	writeWithdrawn(&doc, wait.Withdrawn, true)
	if wait.Closed != nil {
		writeHeading(&doc, closedHeading)
		fmt.Fprintf(&doc, "%s closed at %s. Nothing holds it now.\n", issue.Key, waitTime(*wait.Closed))
		return doc.String(), nil
	}
	items := 0
	section := func(heading string) {
		items++
		writeHeading(&doc, heading)
	}
	if wait.Unread != nil {
		section(unreadHeading)
		// The cause keeps Dispatch's own words (a failed read's message, what it said of each check),
		// so it is written as code, never read as markdown (writeAgentText).
		fmt.Fprintf(&doc, "The newest read of the checks does not count, since %s:\n", waitTime(wait.Unread.Since))
		writeAgentText(&doc, "", dispatchbody.LineFeeds(wait.Unread.Cause))
	}
	if wait.Unapproved != nil {
		section(unapprovedHeading)
		fmt.Fprintf(&doc, "A person must approve the current Verification document. Since %s, these checks changed:\n\n", waitTime(wait.Unapproved.Since))
		for _, check := range wait.Unapproved.Checks {
			fmt.Fprintf(&doc, itemMark+"%s\n", codeSpan(check))
		}
	}
	if len(wait.Checks) > 0 || wait.Unlisted != nil {
		section(checksHeading)
		for _, check := range wait.Checks {
			// The when, the answer and the reason are Dispatch's words, each a code span.
			state := codeSpan(check.Answer)
			if check.Reason != "" {
				state += ", " + codeSpan(check.Reason)
			}
			fmt.Fprintf(&doc, itemMark+"%s (%s): %s, since %s\n", codeSpan(check.ID), codeSpan(check.When), state, waitTime(check.Since))
		}
		if wait.Unlisted != nil {
			for _, check := range wait.Unlisted.Checks {
				fmt.Fprintf(&doc, itemMark+"%s: approved, and Dispatch's answer lists no check of it, since %s\n", codeSpan(check), waitTime(wait.Unlisted.Since))
			}
		}
	}
	if holds := wait.ProductionHolds(); len(holds) > 0 {
		section(productionHeading)
		for _, production := range holds {
			fmt.Fprintf(&doc, "The production check of generation %d", production.Generation)
			if production.MergeSHA != "" {
				fmt.Fprintf(&doc, " at merge `%s`", production.MergeSHA)
			}
			fmt.Fprintf(&doc, " is %s, since %s.", production.State, waitTime(production.Since))
			switch {
			case production.Outcome != "":
				fmt.Fprintf(&doc, " Its outcome is %s.", production.Outcome)
			case production.NextLookAt != nil:
				fmt.Fprintf(&doc, " Its next look is at %s.", waitTime(*production.NextLookAt))
			}
			doc.WriteString("\n")
		}
	}
	waitIssues := func(heading string, issues []WaitIssue) {
		if len(issues) == 0 {
			return
		}
		section(heading)
		for _, waiting := range issues {
			fmt.Fprintf(&doc, itemMark+"%s (%s), since %s\n", waiting.Key, waiting.Status, waitTime(waiting.Since))
		}
	}
	waitIssues(beneathHeading, wait.Beneath)
	waitIssues(openChildrenHeading, wait.OpenChildren)
	if len(wait.PullRequests) > 0 {
		section(pullRequestsHeading)
		for _, held := range wait.PullRequests {
			fmt.Fprintf(&doc, itemMark+"%s#%d (%s), since %s\n", held.Repo, held.Number, held.Hold, waitTime(held.Since))
		}
	}
	if len(wait.Defects) > 0 {
		section(reportedDefectsHeading)
		for _, defect := range wait.Defects {
			writeWaitReason(&doc, defect)
		}
	}
	if change := wait.NextChange; change != nil {
		section(nextChangeHeading)
		fmt.Fprintf(&doc, openLineForm+"\n\n", change.Generation, waitTime(change.Since))
		for _, reason := range change.Reasons {
			writeWaitReason(&doc, reason)
		}
	}
	if items == 0 {
		doc.WriteString("\nNothing holds the close now.\n")
	}
	return doc.String(), nil
}

// writeWithdrawn writes the withdrawals of withdrawn of one kind under a heading of their own: the
// requests for new work where requests is set, under "Withdrawn requests", and the reported defects
// otherwise, under "Withdrawn defects", so a request is never named a defect (D11). Each item is
// the kind and id, when it was withdrawn, the withdrawal's reason, and what it said.
func writeWithdrawn(doc *strings.Builder, withdrawn []WaitWithdrawal, requests bool) {
	kind, heading := withdrawnSection(requests)
	first := true
	for _, item := range withdrawn {
		if (item.Kind == DefectKindRequest) != requests {
			continue
		}
		if first {
			writeHeading(doc, heading)
			first = false
		}
		fmt.Fprintf(doc, withdrawnLineForm+"\n", kind, item.ID, waitTime(item.At))
		writeAgentText(doc, itemIndent, strings.TrimSpace(dispatchbody.LineFeeds(item.Reason)))
		fmt.Fprintf(doc, withdrawnTextForm+"\n", kind)
		writeAgentText(doc, itemIndent, strings.TrimSpace(dispatchbody.LineFeeds(item.Text)))
	}
}

// writeWaitReason writes one reason of a change, or one reported defect, as an item of the list:
// its kind and id, the check it is about where it names one, the role that reported it (who
// asked, for a request for new work) and the head it saw it at where the reason has them, since
// when it stands, and its text beneath, each line of it indented under the item.
func writeWaitReason(doc *strings.Builder, reason WaitReason) {
	fmt.Fprintf(doc, reasonLineForm, reason.Kind, reason.ID)
	if reason.Check != "" {
		fmt.Fprintf(doc, reasonCheckForm, codeSpan(reason.Check))
	}
	switch {
	case reason.Role != "" && reason.Kind == DefectKindRequest:
		fmt.Fprintf(doc, ", asked by the %s", reason.Role)
	case reason.Role != "":
		fmt.Fprintf(doc, ", reported by the %s", reason.Role)
	}
	if reason.Head != "" {
		fmt.Fprintf(doc, " at head %s", codeSpan(reason.Head))
	}
	fmt.Fprintf(doc, ", since %s", waitTime(reason.Since))
	if text := strings.TrimSpace(dispatchbody.LineFeeds(reason.Text)); text != "" {
		doc.WriteString(":\n")
		writeAgentText(doc, itemIndent, text)
		return
	}
	doc.WriteString("\n")
}

// writeHeading writes heading as a `##` heading of close-wait.md, a blank line before and after it.
func writeHeading(doc *strings.Builder, heading string) {
	fmt.Fprintf(doc, "\n%s%s\n\n", headingMark, heading)
}

// waitTime is a moment as close-wait.md writes it: UTC, to the second (waitTimeLayout).
func waitTime(at time.Time) string {
	return at.UTC().Format(waitTimeLayout)
}

// writeAgentText writes text under indent as an indented code block: a blank line, then each line
// of it four spaces past the content column of the item it stands in, which CommonMark reads as
// code whatever the line holds. A block quote would not do: `> ## Closed` is an h2 inside the
// quote, since a quote moves a heading rather than stopping one. The caller normalises the line
// feeds first (dispatchbody.LineFeeds): Dispatch turns each lone CR of an upload into a line feed,
// so a text split on "\n" alone would write a CR inside a line that the document then breaks
// there, outside the block.
func writeAgentText(doc *strings.Builder, indent, text string) {
	doc.WriteString("\n")
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) == "" {
			doc.WriteString("\n")
			continue
		}
		fmt.Fprintf(doc, "%s%s%s\n", indent, codeIndent, line)
	}
	doc.WriteString("\n")
}

// codeSpan is word as a markdown code span whose fence is one backtick longer than the longest run
// of backticks in it, with a space inside each fence where the word begins or ends with one, so a
// word an agent chose cannot end the span early. A word that holds a line feed is written with its
// feeds as spaces, since a code span holds no line break.
func codeSpan(word string) string {
	word = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, dispatchbody.LineFeeds(word))
	longest, run := 0, 0
	for _, r := range word {
		if r == '`' {
			run++
			longest = max(longest, run)
			continue
		}
		run = 0
	}
	fence := strings.Repeat("`", longest+1)
	pad := ""
	if strings.HasPrefix(word, "`") || strings.HasSuffix(word, "`") || strings.HasPrefix(word, " ") || strings.HasSuffix(word, " ") {
		pad = " "
	}
	return fence + pad + word + pad + fence
}
