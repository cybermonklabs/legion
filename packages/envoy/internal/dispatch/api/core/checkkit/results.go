package checkkit

import (
	"context"
	"errors"
	"fmt"

	"regexp"
	"slices"
	"strings"

	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/redact/credentials"
)

var switchedRunBranchPrefix = regexp.MustCompile(`^git[ \t]+switch[ \t]+([[:alnum:]][[:alnum:]_./-]*)[ \t]*(?:&&|$)`)

const (
	CheckWhenAfterMerge    = "after_merge"
	CheckWhenDefaultBranch = "default_branch"
)

const CheckResultReadingRunes = 80

type CheckResultInput struct {
	Actor           *model.Actor `json:"actor"`
	Check           string       `json:"check" required:"true"`
	Surface         string       `json:"surface"`
	Run             string       `json:"run"`
	RunBranch       string       `json:"run_branch" description:"The branch of the recorded run. Supersession uses the run branch captured with the measurement."`
	Observed        string       `json:"observed"`
	Commit          string       `json:"commit" required:"true"`
	NegativeControl string       `json:"negative_control"`
	Verdict         string       `json:"verdict" required:"true"`
	Failed          int          `json:"failed"`
	Skipped         int          `json:"skipped"`
	Excluded        int          `json:"excluded"`
	Screenshots     []string     `json:"screenshots"`
	RequestID       string       `json:"request_id"`
	Ran             *bool        `json:"ran"`
}

type ResultWrite struct {
	CheckResultInput `dispatch:"private"`
	CarriedFrom      *string
	Reason           string
}

type IssueCheckResults struct {
	Checks                 []displaymodel.CheckBlock `json:"checks"`
	Issue                  string                    `json:"issue"`
	VerificationArtifactID string                    `json:"verification_artifact_id"`
}

type ResultsView struct {
	Standing       bool                   `json:"-" dispatch:"private"`
	Check          string                 `json:"-" dispatch:"private"`
	NoComparisons  bool                   `json:"-" dispatch:"private"`
	ExcludeResults bool                   `json:"-" dispatch:"private"`
	QueueWriters   bool                   `json:"-" dispatch:"private"`
	EveryResult    bool                   `json:"-" dispatch:"private"`
	PlaceAtACut    func(index int) string `json:"-" dispatch:"private"`
	resultBases    bool
}

func (s *Server) ReadIssueChecksView(ctx context.Context, issueKey, at string, readOnly bool, gate *CiGate, trees *texttrees.Reader, view ResultsView) (IssueCheckResults, *ComparisonReader, error) {
	view.resultBases = at == NoCommitNamed && gate == nil && !view.ExcludeResults
	body, reader, err := s.DiscoverIssueChecks(ctx, issueKey, at, readOnly, gate, trees, view, nil)
	if reader != nil {
		if flushErr := delivery.RequestCIWholeReads(ctx, s.Deps.Store.Pool, reader.WholeReads); flushErr != nil {
			return IssueCheckResults{}, nil, flushErr
		}
	}
	if err != nil {
		return IssueCheckResults{}, nil, err
	}
	return body, reader, nil
}

func (s *Server) DiscoverIssueChecks(
	ctx context.Context, issueKey, at string, readOnly bool, gate *CiGate, trees *texttrees.Reader,
	view ResultsView, projection *IssueStateVerification,
) (IssueCheckResults, *ComparisonReader, error) {
	if gate == nil && githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	_, atCut := asof.CutFrom(ctx)
	narrowed, selected := view.Standing || view.Check != "", CheckResultSelect
	if narrowed {
		selected = core.CheckResultSelectWithoutObserved
	}
	read, err := s.readIssueChecks(ctx, s.Deps.Store.Pool, s.Deps.Docs, issueKey, selected, trees, projection)
	if err != nil {
		return IssueCheckResults{}, nil, err
	}
	body := IssueCheckResults{Checks: []displaymodel.CheckBlock{}, Issue: issueKey, VerificationArtifactID: read.document}
	if read.document == "" {
		return body, nil, nil
	}
	checks := read.checks
	var reader *ComparisonReader
	if atCut {
		if !view.EveryResult {
			for index := range checks {
				withholdUnseenResults(ctx, &checks[index], comparison{})
			}
		}
	} else {
		ctx = store.WithBackgroundPass(ctx)
		reader, err = s.judgeIssueChecks(ctx, read, judging{
			at: at, readOnly: readOnly, resultBases: view.resultBases, queued: view.QueueWriters && at == NoCommitNamed && !readOnly,
			withhold: !view.EveryResult, gate: gate, projection: projection,
		})
		if err != nil {
			return IssueCheckResults{}, reader, err
		}
	}
	if view.Check != "" {
		index := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == view.Check })
		if index == -1 {
			checks = checks[:0]
		} else {
			checks = checks[index : index+1]
		}
	}
	var ofCI []bool
	if atCut {
		if ofCI, err = read.words.provedByCI(ctx, s.Deps.Store.Pool, read.document, checks); err != nil {
			return IssueCheckResults{}, reader, err
		}
	}
	placeAtACut := view.PlaceAtACut
	if placeAtACut == nil {
		placeAtACut = asof.ElementsOf("/checks")
	}
	for index := range checks {
		check := &checks[index]
		if atCut {
			if view.Standing {
				keepResultsThatMayStand(check)
			}
			if place := placeAtACut(index); place != "" {
				checkAtTheCut(ctx, check, place, ofCI[index])
			}
		} else if view.Standing {
			keepStandingResults(check)
		}
		if view.ExcludeResults {
			check.Results = []displaymodel.CheckResult{}
		}
		if view.NoComparisons {
			check.ComparedWith = check.ComparedWith[:0]
			check.PassStands.Subjects = nil
		}
	}
	if narrowed {
		if err := loadObserved(ctx, s.Deps.Store.Pool, checks); err != nil {
			return IssueCheckResults{}, reader, err
		}
	}
	for index := range checks {
		check := &checks[index]
		for i := range check.Results {
			trees.Text(&check.Results[i].ObservedTree, check.Results[i].Observed)
		}
	}
	body.Checks = checks
	return body, reader, nil
}

// issueChecks is an issue's Verification with its checks, each with its recorded results. document
// is "" where the issue holds no Verification.
type issueChecks struct {
	issue, document string
	repo            core.RepositoryAnswer
	checks          []displaymodel.CheckBlock
	words           *checkWordsAtTheCut
}

// readIssueChecks reads on q alone, but for the words of a Verification with no approved version
// that projection does not give: documents reads those on a connection of its own, and where it is
// nil they are refused with errVerificationMoved.
func (s *Server) readIssueChecks(
	ctx context.Context, q core.Queryer, documents docs.API, issueKey, selected string,
	trees *texttrees.Reader, projection *IssueStateVerification,
) (issueChecks, error) {
	_, atCut := asof.CutFrom(ctx)
	var artifact model.Artifact
	var held bool
	var repo core.RepositoryAnswer
	var err error
	if atCut {
		artifact, held, err = s.VerificationDocument(ctx, q, issueKey, "")
	} else {
		artifact, held, repo, err = s.VerificationDocumentOfRead(ctx, q, issueKey)
	}
	if err != nil || !held {
		return issueChecks{issue: issueKey}, err
	}
	var checks []displaymodel.CheckBlock
	var words *checkWordsAtTheCut
	if atCut {
		checks, words, err = s.checkBlocksAtTheCut(ctx, q, artifact, trees)
	} else {
		checks, err = preparedCheckBlocks(ctx, q, documents, artifact, trees, projection)
	}
	if err != nil {
		return issueChecks{}, err
	}
	recorded, err := loadCheckResults(ctx, q, artifact.ID, selected)
	if err != nil {
		return issueChecks{}, err
	}
	retracted, err := LoadCheckResultRetractions(ctx, q, artifact.ID)
	if err != nil {
		return issueChecks{}, err
	}
	for index := range checks {
		results := recorded[checks[index].BlockID]
		if results == nil {
			results = []displaymodel.CheckResult{}
		}
		for result := range results {
			if retraction, held := retracted[results[result].ID]; held {
				results[result].Retracted = &retraction
			}
		}
		checks[index].Results = results
	}
	return issueChecks{issue: issueKey, document: artifact.ID, repo: repo, checks: checks, words: words}, nil
}

// judging is how judgeIssueChecks judges. withhold leaves out of each check the results that are not in the
// reader's list.
type judging struct {
	at                                                  string
	readOnly, resultBases, queued, readsAhead, withhold bool
	gate                                                *CiGate
	projection                                          *IssueStateVerification
}

// judgeIssueChecks writes into the checks of read where each result and each check stands now, by
// what the store and GitHub answer. An error can come with the reader, whose WholeReads are owed.
func (s *Server) judgeIssueChecks(ctx context.Context, read issueChecks, ask judging) (*ComparisonReader, error) {
	checks := read.checks
	var finishLearning func()
	if s.Deps.ResultsGitHubForAPI() != nil {
		var release func()
		var err error
		limit := &s.CheckReads
		if ask.resultBases {
			limit = &s.ResultsReads
		}
		if ask.queued {
			release, finishLearning, err = s.TakeResultsReadForWriter(ctx, read.issue, limit)
		} else {
			release, err = limit.Take(ctx)
		}
		if err != nil {
			return nil, err
		}
		if finishLearning != nil {
			defer finishLearning()
		}
		defer release()
	}
	reader := NewComparisonReader(s.Server, ask.at, ask.readOnly, map[string]core.RepositoryAnswer{read.issue: read.repo})
	reader.ShareGitHubFacts(ctx)
	reader.readsAhead = ask.readsAhead
	reader.resultBases = ask.resultBases && slices.ContainsFunc(checks, func(check displaymodel.CheckBlock) bool {
		return check.When == CheckWhenAfterMerge && len(check.Results) != 0
	})
	if err := SeedPreparedCheckWords(reader, ask.projection, checks); err != nil {
		return reader, err
	}
	if ask.readsAhead {
		if err := reader.words.wordsAhead(ctx, s.Deps.Store.Pool, read.document, checks); err != nil {
			return reader, err
		}
	}
	if ask.gate != nil {
		reader.gateHeads = ask.gate.Heads
	}
	reader.Learn(ctx, checks)
	if finishLearning != nil {
		finishLearning()
	}
	if err := reader.PrepareAnswers(ctx, read.issue, checks, ask.gate); err != nil {
		return nil, err
	}
	compared := make([]comparison, len(checks))
	for index := range checks {
		var err error
		if compared[index], err = reader.Answer(ctx, &checks[index]); err != nil {
			return reader, err
		}
	}
	if ask.withhold {
		for index := range checks {
			withholdUnseenResults(ctx, &checks[index], compared[index])
		}
	}
	// These placements are no evidence for pass_stands, which withholdUnseenResults judges again.
	if ask.resultBases {
		reader.recordedBasesAhead(ctx, checks)
		for index := range checks {
			if checks[index].When == CheckWhenAfterMerge {
				reader.placeAfterMergeResults(ctx, &checks[index])
			}
		}
	}
	return reader, nil
}

// switchedRunBranch reads the explicit leading branch switch of a recorded command.
// Free-form run prose and commit-only checkouts do not establish a branch.
func SwitchedRunBranch(run string) string {
	fields := switchedRunBranchPrefix.FindStringSubmatch(strings.TrimSpace(run))
	if fields == nil || !ValidResultRunBranch(fields[1]) {
		return ""
	}
	return fields[1]
}

func ValidResultRunBranch(branch string) bool {
	return branch != "" && branch != "HEAD" && !commitid.Valid(branch) && !strings.ContainsFunc(branch, unicode.IsSpace)
}

func keepStandingResults(check *displaymodel.CheckBlock) {
	count := len(check.Results)
	check.ResultCount = &count
	if count < 2 {
		return
	}
	keep := decidingResults(*check)
	for _, result := range check.Results {
		if _, held := keep[result.ID]; held && result.Supersession != nil {
			keep[result.Supersession.Supersedes] = struct{}{}
		}
	}
	check.Results = slices.DeleteFunc(check.Results, func(result displaymodel.CheckResult) bool {
		_, held := keep[result.ID]
		return !held
	})
}

// decidingResults names the results that a reader tells the state of check by: its newest, the ones
// that its standing and its CI name, and, of those that count, the newest, the newest that is not
// retracted, the newest of these under the present words, and the newest of these at each commit
// that stands.
func decidingResults(check displaymodel.CheckBlock) map[string]struct{} {
	keep := make(map[string]struct{})
	if len(check.Results) == 0 {
		return keep
	}
	for _, id := range check.PassStands.Results {
		keep[id] = struct{}{}
	}
	for _, subject := range check.PassStands.Subjects {
		for _, id := range subject.Results {
			keep[id] = struct{}{}
		}
		if subject.CI != nil && subject.CI.Result != "" {
			keep[subject.CI.Result] = struct{}{}
		}
	}
	if check.CI != nil {
		if check.CI.Result != "" {
			keep[check.CI.Result] = struct{}{}
		} else if check.CI.Commit == "" {
			if i := slices.IndexFunc(check.Results, func(result displaymodel.CheckResult) bool {
				return strings.HasPrefix(result.ID, core.CiResultIDPrefix)
			}); i >= 0 {
				keep[check.Results[i].ID] = struct{}{}
			}
		}
	}
	var counted, standing, named *displaymodel.CheckResult
	atBasis := map[string]*displaymodel.CheckResult{}
	pick := func(slot **displaymodel.CheckResult, result *displaymodel.CheckResult) {
		if *slot == nil || result.CreatedAt.After((*slot).CreatedAt) {
			*slot = result
		}
	}
	for i := range check.Results {
		result := &check.Results[i]
		if result.NotCounted != "" {
			continue
		}
		pick(&counted, result)
		if result.Retracted != nil {
			continue
		}
		pick(&standing, result)
		if result.CheckWordsMoved != nil && *result.CheckWordsMoved {
			continue
		}
		if result.CommitStands != nil && result.CommitStands.Answer == model.CommitAtBasis {
			newest := atBasis[result.CommitSHA]
			pick(&newest, result)
			atBasis[result.CommitSHA] = newest
		}
		if result.CommitSHA != "" {
			pick(&named, result)
		}
	}
	keep[check.Results[0].ID] = struct{}{}
	for _, result := range [...]*displaymodel.CheckResult{counted, standing, named} {
		if result != nil {
			keep[result.ID] = struct{}{}
		}
	}
	for _, result := range atBasis {
		keep[result.ID] = struct{}{}
	}
	return keep
}

func (input CheckResultInput) Refusal() error {
	if strings.TrimSpace(input.Check) == "" {
		return core.InputErrorf("check", apicode.ResultInput, "check names the check block the result proves")
	}
	if input.Verdict != "pass" && input.Verdict != "fail" {
		return core.InputErrorf("verdict", apicode.ResultInput, "verdict is pass or fail")
	}
	if input.RequestID != "" && !core.CheckResultRequest.MatchString(input.RequestID) {
		return core.InputErrorf("request_id", apicode.ResultInput,
			"request_id is optional, and names the request the attempt answered: step/<Legion step record id> or delivery/<delivery id>, the id 1 to 128 characters of A-Z, a-z, 0-9, ., _, : and -")
	}
	if input.Ran != nil && !*input.Ran && input.Verdict != "fail" {
		return core.Errorf(apicode.ResultContradicts,
			"a check that did not run (ran false) proves nothing, so its verdict is fail; this one is %s", input.Verdict)
	}
	if !commitid.Valid(input.Commit) {
		return core.InputErrorf("commit", apicode.ResultInput, "commit is the commit the check ran at: "+commitid.Words)
	}
	for _, count := range []struct {
		name  string
		cases int
	}{{"failed", input.Failed}, {"skipped", input.Skipped}, {"excluded", input.Excluded}} {
		if count.cases < 0 || !core.FitsIntegerColumn(count.cases) {
			return core.Errorf(apicode.ResultInput, "%s counts cases, from 0 to %d", count.name, core.MaxIntegerColumn)
		}
	}
	if input.Verdict == "pass" && (input.Failed > 0 || input.Skipped > 0 || input.Excluded > 0) {
		return core.Errorf(apicode.ResultContradicts,
			"a pass counts no failed, skipped or excluded case; this one counts %d failed, %d skipped and %d excluded",
			input.Failed, input.Skipped, input.Excluded)
	}
	return nil
}

var VerificationDocumentQuery = `select ` + docs.ArtifactColumns +
	documentkit.RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, "$1", model.ArtifactRoleVerification) + `
		and ($2 = '' or slug = $2)` + documentkit.RoleHolderFirst

var verificationDocumentQueryAtCut = `
		select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + `
		where issue_key = $1 and ` + inboxsql.DocumentRolePredicate("", model.ArtifactRoleVerification) + ` and ($2 = '' or slug = $2)
		limit 1
	`

func (s *Server) VerificationDocument(ctx context.Context, q core.Queryer, issueKey, slug string) (model.Artifact, bool, error) {
	var row pgx.Row
	if _, atCut := asof.CutFrom(ctx); atCut {
		row = q.QueryRow(ctx, verificationDocumentQueryAtCut, issueKey, slug)
	} else {
		row = q.QueryRow(ctx, VerificationDocumentQuery, issueKey, slug)
	}
	artifact, err := docs.ScanArtifact(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, nil
	}
	if err != nil {
		return model.Artifact{}, false, fmt.Errorf("read the Verification document of %s: %w", issueKey, err)
	}
	return artifact, true, nil
}

var verificationDocumentOfReadQuery = `
	with recursive subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `
	select ` + docs.ArtifactColumns + `, issue_repo.own, issue_repo.resolved, coalesce(issue_repo.too_deep, false)` +
	documentkit.RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin+`
	left join (
		select `+refs.IssueRepoColumns+` from issues i `+refs.IssueRepoJoin+` where i.key = $1
	) issue_repo (own, resolved, too_deep) on true`, "$1", model.ArtifactRoleVerification) + documentkit.RoleHolderFirst

func (s *Server) VerificationDocumentOfRead(ctx context.Context, q core.Queryer, issueKey string) (model.Artifact, bool, core.RepositoryAnswer, error) {
	var repo core.RepoScan
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, verificationDocumentOfReadQuery, issueKey), repo.Targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, core.RepositoryAnswer{}, nil
	}
	if err != nil {
		return model.Artifact{}, false, core.RepositoryAnswer{}, fmt.Errorf("read the Verification document of %s: %w", issueKey, err)
	}
	return artifact, true, repo.Answer(issueKey), nil
}

func ValidCICheck(check displaymodel.CheckBlock, hasOrdinaryResult bool) bool {
	attributes := docs.CheckAttributesOfBlock(check)
	if _, _, staging := docs.StagingTargetSelector(attributes.CICheck); staging {
		return false
	}
	return docs.CarriesCICheck(attributes) && docs.CICheckRule(attributes) == "" && !hasOrdinaryResult
}

func AddressChecks(checks []displaymodel.CheckBlock, artifact model.Artifact) {
	issueKey := ""
	if artifact.IssueKey != nil {
		issueKey = *artifact.IssueKey
	}
	for index := range checks {
		checks[index].IssueKey = issueKey
		checks[index].Ref, _ = text.FormatBlockRef(text.Ref{
			Kind: "block", IssueKey: issueKey, ID: artifact.Slug, Block: checks[index].BlockID,
		})
	}
}

const lineMark = "…"

// ResultLineText is what a route that answers a result line says of the text the line carries
// (LineText).
var ResultLineText = fmt.Sprintf("The line carries the reading's words as written, joined by single spaces, "+
	"but for each word that holds part of a credential: one the detector finds by gitleaks' default rules "+
	"and the rules Dispatch adds to them (internal/redact/credentials/credentials.toml), also where a mark "+
	"such as , . ) or : follows it, or a token of a form that Dispatch's logs mask (internal/credentialform). "+
	"It marks each run of such words with one … in its place. It reads the first %d bytes of the reading, "+
	"leaving out the word that limit runs through, and cuts what is left at a word boundary to %d runes "+
	"with … at the cut. A first word longer than that is cut inside it, before the letters, digits, - and _ "+
	"that would end the cut, so the cut shortens no issue key. If that leaves nothing of the reading, the "+
	"line carries none of it and no ….",
	credentials.ScanBytes, CheckResultReadingRunes)

// LineText is the words of s that a result line publishes: each run of words that holds part of a
// credential (lineSpans) becomes one lineMark, and the rest is cut to CheckResultReadingRunes.
func LineText(s string) string {
	return lineCut(lineWordsThrough(s, lineSpans(s), CheckResultReadingRunes))
}

// lineSpans is the span of each credential in s that a line leaves out, in order and joined where
// they overlap or touch: each credential the detector finds (credentials.Spans), and each token of
// a form of credentialform, the forms Dispatch's logs and the broker's record mask, whose rules in
// the detector can ask for more of a token than its form does (xoxe-1-…, sk-ant-sid01-…). It reads
// no more of s than the detector does, which hides the rest.
func lineSpans(s string) [][]int {
	found := credentials.Spans(s)
	for _, span := range credentialform.Spans(s[:min(len(s), credentials.ScanBytes)]) {
		found = append(found, []int{span.From, span.To})
	}
	return mergedSpans(found)
}

func mergedSpans(spans [][]int) [][]int {
	slices.SortFunc(spans, func(a, b []int) int { return a[0] - b[0] })
	var out [][]int
	for _, span := range spans {
		if last := len(out) - 1; last >= 0 && span[0] <= out[last][1] {
			out[last][1] = max(out[last][1], span[1])
			continue
		}
		out = append(out, []int{span[0], span[1]})
	}
	return out
}

func lineWordsThrough(s string, found [][]int, budget int) string {
	var kept strings.Builder
	runes, offset := 0, 0
	lastDropped := false
	for word := range strings.FieldsSeq(s) {
		if runes > budget {
			break
		}
		start := offset + strings.Index(s[offset:], word)
		offset = start + len(word)
		for len(found) > 0 && found[0][1] <= start {
			found = found[1:]
		}
		dropped := word == lineMark || (len(found) > 0 && found[0][0] < offset)
		if dropped {
			if lastDropped {
				continue
			}
			word = lineMark
		}
		lastDropped = dropped
		if kept.Len() > 0 {
			kept.WriteByte(' ')
			runes++
		}
		kept.WriteString(word)
		runes += utf8.RuneCountInString(word)
	}
	return kept.String()
}

func lineCut(kept string) string {
	head, cut := text.HeadWords(kept, CheckResultReadingRunes)
	if !cut {
		if head == "" || head == lineMark {
			return ""
		}
		return head
	}
	if head == lineMark {
		head = text.HeadRunes(kept, CheckResultReadingRunes)
	}
	head = wholeWordEnd(kept, head)
	if head == "" || head == lineMark {
		return ""
	}
	if !strings.HasSuffix(head, lineMark) {
		return head + lineMark
	}
	return head
}

// wholeWordEnd takes from a head of kept that the cut ends inside a word the letters, digits, - and _
// it ends with, so the cut leaves no shorter issue key, number or name than the reading wrote:
// https://example.com/a/ACME-1234 cut inside its key keeps https://example.com/a/. A head that kept
// does not start with, because the cut replaced a byte that is not UTF-8 with U+FFFD, stays as it is.
func wholeWordEnd(kept, head string) string {
	if !strings.HasPrefix(kept, head) || len(head) == len(kept) {
		return head
	}
	if next, _ := utf8.DecodeRuneInString(kept[len(head):]); unicode.IsSpace(next) {
		return head
	}
	return strings.TrimRight(strings.TrimRightFunc(head, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_'
	}), " \t\n")
}

func (s *Server) RequireIssueExists(ctx context.Context, key string) error {
	err := s.RefuseMissingIssueOnPool(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.NotFound, "issue not found")
	}
	return err
}

func NonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
