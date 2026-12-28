package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	CloseWaitDocumentName = "close-wait.md"
	CloseWaitDocumentSlug = "close-wait-md"
)

type StoredWait struct {
	Entered                time.Time         `json:"entered"`
	EnteredGeneration      uint64            `json:"enteredGeneration,omitempty"`
	UnlistedTold           []string          `json:"unlistedTold,omitempty"`
	Checks                 []WaitCheck       `json:"checks,omitempty"`
	IndependentPassesOwed  []string          `json:"independentPassesOwed,omitempty"`
	IndependentPassHeads   map[string]string `json:"independentPassHeads,omitempty"`
	RetainedDelivery       *WaitDelivery     `json:"retainedDelivery,omitempty"`
	Production             *WaitProduction   `json:"production,omitempty"`
	ProductionChecks       []WaitProduction  `json:"productionChecks,omitempty"`
	Beneath                []WaitIssue       `json:"beneath,omitempty"`
	OpenChildren           []WaitIssue       `json:"openChildren,omitempty"`
	PullRequests           []WaitPullRequest `json:"pullRequests,omitempty"`
	InFlight               []WaitHead        `json:"inFlight,omitempty"`
	Defects                []WaitReason      `json:"defects,omitempty"`
	NextChange             *WaitChange       `json:"nextChange,omitempty"`
	Unread                 *WaitUnread       `json:"unread,omitempty"`
	Unapproved             *WaitUnapproved   `json:"unapproved,omitempty"`
	Unlisted               *WaitUnapproved   `json:"unlisted,omitempty"`
	Ended                  *WaitChangeEnd    `json:"ended,omitempty"`
	Withdrawn              []WaitWithdrawal  `json:"withdrawn,omitempty"`
	Closed                 *time.Time        `json:"closed,omitempty"`
	Failed                 *WaitFailed       `json:"failed,omitempty"`
	VerificationArtifactID string            `json:"verificationArtifactId,omitempty"`
}

func (w StoredWait) ProductionHolds() []WaitProduction {
	if w.Production == nil || w.Production.OpenedAt != nil {
		return w.ProductionChecks
	}
	return append([]WaitProduction{*w.Production}, w.ProductionChecks...)
}

// WaitHead is a task head an open pull request of the issue still holds. It is not work no merge
// holds, so it is no reason of a change, and it holds the close until a read classifies it.
type WaitHead struct {
	Task  string    `json:"task,omitempty"`
	Head  string    `json:"head"`
	Since time.Time `json:"since"`
}

type WaitCheck struct {
	ID     string    `json:"id"`
	When   string    `json:"when"`
	Answer string    `json:"answer"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
}

type WaitProduction struct {
	State      string       `json:"state"`
	Generation uint64       `json:"generation"`
	MergeSHA   string       `json:"merge,omitempty"`
	OpenedAt   *time.Time   `json:"openedAt,omitempty"`
	Outcome    CheckOutcome `json:"outcome,omitempty"`
	NextLookAt *time.Time   `json:"nextLookAt,omitempty"`
	Since      time.Time    `json:"since"`
}

type WaitIssue struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

type WaitPullRequest struct {
	Repo   string          `json:"repo"`
	Number int             `json:"number"`
	Hold   PullRequestHold `json:"hold"`
	Since  time.Time       `json:"since"`
}

type WaitReason struct {
	ID    int64      `json:"id"`
	Kind  DefectKind `json:"kind"`
	Text  string     `json:"text"`
	Check string     `json:"check,omitempty"`
	Role  claim.Role `json:"role,omitempty"`
	Head  string     `json:"head,omitempty"`
	Since time.Time  `json:"since"`
}

type WaitWithdrawal struct {
	ID     int64      `json:"id"`
	Kind   DefectKind `json:"kind,omitempty"`
	Text   string     `json:"text"`
	Reason string     `json:"reason"`
	At     time.Time  `json:"at"`
}

type WaitChange struct {
	Generation uint64       `json:"generation"`
	Reasons    []WaitReason `json:"reasons"`
	Since      time.Time    `json:"since"`
}

func DecodeWaitChange(closeWait json.RawMessage, generation uint64) (*WaitChange, error) {
	var wait struct {
		NextChange *WaitChange `json:"nextChange"`
	}
	if err := json.Unmarshal(closeWait, &wait); err != nil {
		return nil, err
	}
	if wait.NextChange == nil || wait.NextChange.Generation != generation {
		return nil, nil
	}
	return wait.NextChange, nil
}

type WaitUnread struct {
	Cause string    `json:"cause"`
	Since time.Time `json:"since"`
}

type WaitUnapproved struct {
	Checks []string  `json:"checks"`
	Since  time.Time `json:"since"`
}

type WaitFailed struct {
	ReadAt       time.Time       `json:"readAt"`
	Checks       []WaitCheck     `json:"checks,omitempty"`
	OpenChildren []WaitIssue     `json:"openChildren,omitempty"`
	Unapproved   *WaitUnapproved `json:"unapproved,omitempty"`
	Unlisted     *WaitUnapproved `json:"unlisted,omitempty"`
	Unread       *WaitUnread     `json:"unread,omitempty"`
	InFlight     []WaitHead      `json:"inFlight,omitempty"`
	Counted      bool            `json:"counted,omitempty"`
}

type WaitDelivery struct {
	Repo string                       `json:"repo"`
	Pull int                          `json:"pullRequest"`
	Head string                       `json:"head,omitempty"`
	SHA  string                       `json:"merge,omitempty"`
	Owed []IndependentPassRequirement `json:"independentPassesOwed,omitempty"`
}

type WaitChangeEnd struct {
	Generation  uint64    `json:"generation"`
	PullRequest int       `json:"pullRequest,omitempty"`
	At          time.Time `json:"at"`
}

var ErrNoStoredWait = errors.New("the issue holds no stored wait")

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
	inFlightHeading          = "Heads still in flight"
	reportedDefectsHeading   = "Reported defects"
	nextChangeHeading        = "Next change"
)

var closeWaitHeadings = []string{endedHeading, withdrawnDefectsHeading, withdrawnRequestsHeading, closedHeading,
	unreadHeading, unapprovedHeading, checksHeading, productionHeading, beneathHeading, openChildrenHeading,
	pullRequestsHeading, inFlightHeading, reportedDefectsHeading, nextChangeHeading}

func withdrawnSection(requests bool) (DefectKind, string) {
	if requests {
		return DefectKindRequest, withdrawnRequestsHeading
	}
	return DefectKindDefect, withdrawnDefectsHeading
}

const (
	mergedLineForm    = "Change %d merged as pull request #%d at %s."
	endedLineForm     = "Change %d ended with no pull request at %s."
	openLineForm      = "Change %d is open since %s. It carries these reasons:"
	reasonLineForm    = itemMark + "%s %d"
	reasonCheckForm   = " about %s"
	withdrawnLineForm = itemMark + "%s %d, withdrawn at %s, because:"
	withdrawnTextForm = itemIndent + "The %s was:"
)

const (
	itemMark   = "- "
	itemIndent = "  "
	codeIndent = "    "
)

const waitTimeLayout = "2006-01-02 15:04:05 UTC"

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
		fmt.Fprintf(&doc, "The newest read of the checks does not count, since %s:\n", waitTime(wait.Unread.Since))
		writeAgentText(&doc, "", lineending.ToLF(wait.Unread.Cause))
	}
	if wait.Unapproved != nil {
		section(unapprovedHeading)
		fmt.Fprintf(&doc, "A person must approve the current Verification document. Since %s, these checks changed:\n\n", waitTime(wait.Unapproved.Since))
		for _, check := range wait.Unapproved.Checks {
			fmt.Fprintf(&doc, itemMark+"%s\n", codeSpan(check))
		}
	}
	if len(wait.Checks) > 0 || wait.Unlisted != nil || len(wait.IndependentPassesOwed) > 0 {
		section(checksHeading)
		for _, check := range wait.Checks {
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
		for _, task := range wait.IndependentPassesOwed {
			fmt.Fprintf(&doc, itemMark+"Task %s needs a current independent pass.\n", codeSpan(task))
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
	if len(wait.InFlight) > 0 {
		section(inFlightHeading)
		for _, head := range wait.InFlight {
			fmt.Fprintf(&doc, itemMark+"%s, which an open pull request of this issue still holds", codeSpan(head.Head))
			if head.Task != "" {
				fmt.Fprintf(&doc, ", passed by task %s", head.Task)
			}
			fmt.Fprintf(&doc, ", since %s\n", waitTime(head.Since))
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
		writeAgentText(doc, itemIndent, strings.TrimSpace(lineending.ToLF(item.Reason)))
		fmt.Fprintf(doc, withdrawnTextForm+"\n", kind)
		writeAgentText(doc, itemIndent, strings.TrimSpace(lineending.ToLF(item.Text)))
	}
}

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
	if text := strings.TrimSpace(lineending.ToLF(reason.Text)); text != "" {
		doc.WriteString(":\n")
		writeAgentText(doc, itemIndent, text)
		return
	}
	doc.WriteString("\n")
}

func writeHeading(doc *strings.Builder, heading string) {
	fmt.Fprintf(doc, "\n%s%s\n\n", headingMark, heading)
}

func waitTime(at time.Time) string {
	return at.UTC().Format(waitTimeLayout)
}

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

func codeSpan(word string) string {
	word = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, lineending.ToLF(word))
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
