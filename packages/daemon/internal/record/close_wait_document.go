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
// into verifying, after which alone a read of the checks counts. Ended is the change that ended
// last, said once in the version written when it ended. Withdrawn is each reported defect the
// owning architect withdrew, with the reason, that no version Dispatch took has said yet: the one
// builder of a wait carries it (workflow's waitOf), so every writer of the wait keeps it, the
// entry into verifying included, and the row that uploads a version holding it takes exactly
// those out after the upload (Store.ClearWaitWithdrawals), which is what says it once.
// Closed is when the issue closed, set in the last version only.
//
// A report of a defect in retro or merging (workflow's defectReport) stores the wait as well, so
// close-wait.md names the defect before the merge: there the wait holds the reported defects, and
// whatever an earlier entry into verifying left.
type StoredWait struct {
	Entered          time.Time         `json:"entered"`
	Checks           []WaitCheck       `json:"checks,omitempty"`
	Production       *WaitProduction   `json:"production,omitempty"`
	ProductionChecks []WaitProduction  `json:"productionChecks,omitempty"`
	Beneath          []WaitIssue       `json:"beneath,omitempty"`
	OpenChildren     []WaitIssue       `json:"openChildren,omitempty"`
	PullRequests     []WaitPullRequest `json:"pullRequests,omitempty"`
	Defects          []WaitReason      `json:"defects,omitempty"`
	NextChange       *WaitChange       `json:"nextChange,omitempty"`
	Unread           *WaitUnread       `json:"unread,omitempty"`
	Unapproved       *WaitUnapproved   `json:"unapproved,omitempty"`
	Ended            *WaitChangeEnd    `json:"ended,omitempty"`
	Withdrawn        []WaitWithdrawal  `json:"withdrawn,omitempty"`
	Closed           *time.Time        `json:"closed,omitempty"`
	// Failed keeps, from the first failed read in a row, when that read began, whether the read it
	// replaced counted, and the terms only a read gives as the wait showed them, each with its
	// since. close-wait.md does not render it.
	Failed *WaitFailed `json:"failed,omitempty"`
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

// WaitWithdrawal is a reported defect the owning architect withdrew (withdraw_defect): its id, its
// text, the withdrawal's reason and when it was made.
type WaitWithdrawal struct {
	ID     int64     `json:"id"`
	Text   string    `json:"text"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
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
// children, unapproved set and Unread), so each term keeps its since across failed reads. Counted
// says that the read the first failure replaced counted as CloseWaitOf counts a read: it answered,
// it began after the wait's entry (StoredWait.Entered) and its answer decodes, whether or not each
// check's basis names the newest merge. Only then does that one failed read show the kept terms
// whole.
type WaitFailed struct {
	ReadAt       time.Time       `json:"readAt"`
	Checks       []WaitCheck     `json:"checks,omitempty"`
	OpenChildren []WaitIssue     `json:"openChildren,omitempty"`
	Unapproved   *WaitUnapproved `json:"unapproved,omitempty"`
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

// CloseWaitDocument builds the stored wait's document tree. Dispatch's serializer writes the
// Markdown at publication, so an agent's text is a code node, never interpolated into markup.
func CloseWaitDocument(issue Issue) (dispatchbody.Node, error) {
	if len(issue.CloseWait) == 0 {
		return dispatchbody.Node{}, fmt.Errorf("build close-wait.md of %s: %w", issue.Key, ErrNoStoredWait)
	}
	var wait StoredWait
	if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
		return dispatchbody.Node{}, fmt.Errorf("build close-wait.md of %s: decode its stored wait: %w", issue.Key, err)
	}
	doc := waitDocument{tree: dispatchbody.Node{Type: "doc"}}
	doc.heading(1, fmt.Sprintf("What the close of %s waits for", issue.Key))
	var opening []string
	if issue.CloseWaitSince != nil {
		opening = append(opening, fmt.Sprintf("%s waits since %s.", issue.Key, waitTime(*issue.CloseWaitSince)))
	}
	if !wait.Entered.IsZero() {
		opening = append(opening, fmt.Sprintf("It entered verifying at %s.", waitTime(wait.Entered)))
	}
	if len(opening) > 0 {
		doc.paragraph(waitText(strings.Join(opening, " ")))
	}
	if wait.Ended != nil {
		doc.heading(2, "The change that ended")
		if wait.Ended.PullRequest != 0 {
			doc.paragraph(waitText(fmt.Sprintf("Change %d merged as pull request #%d at %s.", wait.Ended.Generation, wait.Ended.PullRequest, waitTime(wait.Ended.At))))
		} else {
			doc.paragraph(waitText(fmt.Sprintf("Change %d ended with no pull request at %s.", wait.Ended.Generation, waitTime(wait.Ended.At))))
		}
	}
	if len(wait.Withdrawn) > 0 {
		doc.heading(2, "Withdrawn defects")
		var items []dispatchbody.Node
		for _, withdrawn := range wait.Withdrawn {
			items = append(items, waitItem(
				waitParagraph(waitText(fmt.Sprintf("defect %d, withdrawn at %s, because:", withdrawn.ID, waitTime(withdrawn.At)))),
				waitCodeBlock(strings.TrimSpace(dispatchbody.LineFeeds(withdrawn.Reason))),
				waitParagraph(waitText("The defect was:")),
				waitCodeBlock(strings.TrimSpace(dispatchbody.LineFeeds(withdrawn.Text))),
			))
		}
		doc.list(items)
	}
	if wait.Closed != nil {
		doc.heading(2, "Closed")
		doc.paragraph(waitText(fmt.Sprintf("%s closed at %s. Nothing holds it now.", issue.Key, waitTime(*wait.Closed))))
		return doc.tree, nil
	}
	items := 0
	section := func(heading string) {
		items++
		doc.heading(2, heading)
	}
	if wait.Unread != nil {
		section("Unread")
		doc.paragraph(waitText(fmt.Sprintf("The newest read of the checks does not count, since %s:", waitTime(wait.Unread.Since))))
		doc.tree.Content = append(doc.tree.Content, waitCodeBlock(dispatchbody.LineFeeds(wait.Unread.Cause)))
	}
	if wait.Unapproved != nil {
		section("Unapproved")
		doc.paragraph(waitText(fmt.Sprintf("A person must approve the current Verification document. Since %s, these checks changed:", waitTime(wait.Unapproved.Since))))
		var checks []dispatchbody.Node
		for _, check := range wait.Unapproved.Checks {
			checks = append(checks, waitItem(waitParagraph(waitCode(check))))
		}
		doc.list(checks)
	}
	if len(wait.Checks) > 0 {
		section("Checks")
		var checks []dispatchbody.Node
		for _, check := range wait.Checks {
			state := []dispatchbody.Node{waitCode(check.ID), waitText(" ("), waitCode(check.When), waitText("): "), waitCode(check.Answer)}
			if check.Reason != "" {
				state = append(state, waitText(", "), waitCode(check.Reason))
			}
			state = append(state, waitText(", since "+waitTime(check.Since)))
			checks = append(checks, waitItem(waitParagraph(state...)))
		}
		doc.list(checks)
	}
	if holds := wait.ProductionHolds(); len(holds) > 0 {
		section("Production check")
		for _, production := range holds {
			line := []dispatchbody.Node{waitText(fmt.Sprintf("The production check of generation %d", production.Generation))}
			if production.MergeSHA != "" {
				line = append(line, waitText(" at merge "), waitCode(production.MergeSHA))
			}
			tail := fmt.Sprintf(" is %s, since %s.", production.State, waitTime(production.Since))
			switch {
			case production.Outcome != "":
				tail += fmt.Sprintf(" Its outcome is %s.", production.Outcome)
			case production.NextLookAt != nil:
				tail += fmt.Sprintf(" Its next look is at %s.", waitTime(*production.NextLookAt))
			}
			doc.paragraph(append(line, waitText(tail))...)
		}
	}
	waitIssues := func(heading string, issues []WaitIssue) {
		if len(issues) == 0 {
			return
		}
		section(heading)
		var items []dispatchbody.Node
		for _, waiting := range issues {
			items = append(items, waitItem(waitParagraph(waitText(fmt.Sprintf("%s (%s), since %s", waiting.Key, waiting.Status, waitTime(waiting.Since))))))
		}
		doc.list(items)
	}
	waitIssues("Issues beneath", wait.Beneath)
	waitIssues("Open children", wait.OpenChildren)
	if len(wait.PullRequests) > 0 {
		section("Pull requests")
		var items []dispatchbody.Node
		for _, held := range wait.PullRequests {
			items = append(items, waitItem(waitParagraph(waitText(fmt.Sprintf("%s#%d (%s), since %s", held.Repo, held.Number, held.Hold, waitTime(held.Since))))))
		}
		doc.list(items)
	}
	if len(wait.Defects) > 0 {
		section("Reported defects")
		var items []dispatchbody.Node
		for _, defect := range wait.Defects {
			items = append(items, waitReason(defect))
		}
		doc.list(items)
	}
	if change := wait.NextChange; change != nil {
		section("Next change")
		doc.paragraph(waitText(fmt.Sprintf("Change %d is open since %s. It carries these reasons:", change.Generation, waitTime(change.Since))))
		var items []dispatchbody.Node
		for _, reason := range change.Reasons {
			items = append(items, waitReason(reason))
		}
		doc.list(items)
	}
	if items == 0 {
		doc.paragraph(waitText("Nothing holds the close now."))
	}
	return doc.tree, nil
}

type waitDocument struct{ tree dispatchbody.Node }

func (d *waitDocument) heading(level int, text string) {
	d.tree.Content = append(d.tree.Content, dispatchbody.Node{Type: "heading", Attrs: map[string]any{"level": level}, Content: []dispatchbody.Node{waitText(text)}})
}

func (d *waitDocument) paragraph(content ...dispatchbody.Node) {
	d.tree.Content = append(d.tree.Content, waitParagraph(content...))
}

func (d *waitDocument) list(items []dispatchbody.Node) {
	if len(items) > 0 {
		d.tree.Content = append(d.tree.Content, dispatchbody.Node{Type: "bullet_list", Content: items})
	}
}

func waitText(text string) dispatchbody.Node {
	return dispatchbody.Node{Type: "text", Text: text}
}

func waitParagraph(content ...dispatchbody.Node) dispatchbody.Node {
	return dispatchbody.Node{Type: "paragraph", Content: content}
}

func waitItem(content ...dispatchbody.Node) dispatchbody.Node {
	return dispatchbody.Node{Type: "list_item", Content: content}
}

func waitCodeBlock(text string) dispatchbody.Node {
	node := dispatchbody.Node{Type: "code_block"}
	if text != "" {
		node.Content = []dispatchbody.Node{waitText(text)}
	}
	return node
}

// waitCode keeps the text of each former code span, including its line-ending normalization.
// The server's serializer chooses delimiters and padding from the code mark.
func waitCode(text string) dispatchbody.Node {
	text = strings.NewReplacer("\n", " ", "\r", " ").Replace(dispatchbody.LineFeeds(text))
	return dispatchbody.Node{Type: "text", Text: text, Marks: []dispatchbody.Mark{{Type: "inlineCode"}}}
}

func waitReason(reason WaitReason) dispatchbody.Node {
	line := []dispatchbody.Node{waitText(fmt.Sprintf("%s %d", reason.Kind, reason.ID))}
	if reason.Check != "" {
		line = append(line, waitText(" about "), waitCode(reason.Check))
	}
	if reason.Role != "" {
		line = append(line, waitText(fmt.Sprintf(", reported by the %s", reason.Role)))
	}
	if reason.Head != "" {
		line = append(line, waitText(" at head "), waitCode(reason.Head))
	}
	line = append(line, waitText(", since "+waitTime(reason.Since)))
	if text := strings.TrimSpace(dispatchbody.LineFeeds(reason.Text)); text != "" {
		line = append(line, waitText(":"))
		return waitItem(waitParagraph(line...), waitCodeBlock(text))
	}
	return waitItem(waitParagraph(line...))
}

// waitTime is a moment as close-wait.md writes it: UTC, to the second.
func waitTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04:05 UTC")
}
