// Package leancopy carries record.CloseWaitOf's facts and answer to the close core's Lean judge
// (internal/core/lean, Cores/Close/Rules.lean's closeWaitOf) and back: the facts as the judge reads
// them (Facts, FactsOf), the internal/core/leancodec writers, readers and marks of those and of
// record.CloseWait, each struct's fields in the order Cores/Close/Rules.lean holds them, and the
// exports of the Lean module Cores.Close.Link (link.go, with the tags leancopy and cgo). Its
// archive is lake build Cores.Close.Link:archive in internal/core/lean. Only tests import this
// package.
//
// Facts is record.CloseFacts with the fields CloseWaitOf reads. Two of them are not Go's layout:
// a read's answer is record.DecodeCheckAnswer's reading of CheckRead.Answer (Answer: absent where
// Answer is empty or does not decode, null where it is JSON null, decoded otherwise), so the JSON
// decoding is Go's and the judge reads its result; and a document block's attributes are its map's
// entries sorted by name, since a map holds each name once and sameCheckBlock reads it by name
// alone. A time is its Unix seconds and its nanoseconds.
package leancopy

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The type numbers of Cores/Close/Link.lean's roundtrip.
const (
	KindFacts uint32 = iota
	KindWait
)

// The kinds of Cores/Close/Link.lean's judge: CloseWaitOf of encoded facts, whether that wait is
// done, and Go's ToLower, ToUpper, SimpleFold and IsSpace of a span of runes, over the copy's tables
// and over the planted Faults.BrokenTable.
const (
	JudgeWait uint32 = iota
	JudgeDone
	JudgeRunes
	JudgeRunesBrokenTable
)

// Time is a time.Time as t.Unix() and t.Nanosecond().
type Time struct{ Sec, Nsec int64 }

func TimeOf(t time.Time) Time { return Time{Sec: t.Unix(), Nsec: int64(t.Nanosecond())} }

// Merge is record.Merge.
type Merge struct {
	Number                int64
	Head, SHA, Base, Repo string
	MergedAt              Time
}

// Rename is one pair of ghrepo.Renames, each side as Repository.String writes it.
type Rename struct{ From, To string }

// CheckBasis is dispatch.CheckBasis without PullRequest.
type CheckBasis struct {
	Kind, Repo, Commit, Branch, MergeCommit string
	Merged                                  bool
}

// PassStandsSubject is dispatch.PassStandsSubject.
type PassStandsSubject struct {
	Basis          CheckBasis
	Answer, Reason string
	Results        []string
}

// PassStands is dispatch.PassStands without Deploy.
type PassStands struct {
	Answer, Reason string
	Subjects       []PassStandsSubject
	Results        []string
	Commit         string
}

// CheckBlock is dispatch.CheckBlock without ArtifactID, CICheck, Subject, Program and
// ComparedNothing.
type CheckBlock struct {
	BlockID, When string
	Branches      []string
	CIRepo        string
	ComparedWith  []CheckBasis
	PassStands    PassStands
}

// Attribute is one entry of dispatch.DocumentBlock.Attributes.
type Attribute struct{ Name, Value string }

// DocumentBlock is dispatch.DocumentBlock, its attributes sorted by name.
type DocumentBlock struct {
	ID, Type   string
	Attributes []Attribute
	Text       string
}

// CheckApproval is record.CheckApproval.
type CheckApproval struct {
	Version           int64
	Approved, Current []DocumentBlock
}

// MergeAncestry is record.MergeAncestry.
type MergeAncestry struct{ Repo, Base, RecordedMerge, BasisMerge string }

// CheckReadAnswer is record.CheckReadAnswer without Children: Results is Results.Checks, and
// AtMergeHead is AtMergeHead.Checks, nil where AtMergeHead is.
type CheckReadAnswer struct {
	Results       []CheckBlock
	AtMergeHead   *[]CheckBlock
	Approval      *CheckApproval
	MergeAncestry []MergeAncestry
}

// The constructors of Cores/Close/Rules.lean's Answer, written as their index.
const (
	AnswerAbsent = iota
	AnswerNull
	AnswerDecoded
)

// Answer is Rules.Answer: Kind is its constructor, and Decoded the answer of AnswerDecoded, nil
// otherwise.
type Answer struct {
	Kind    int
	Decoded *CheckReadAnswer
}

// CheckRead is record.CheckRead without Issue and RecordedAt; Answer is Go's reading of its
// Answer (AnswerOf).
type CheckRead struct {
	// Generation is a uint64, written as Writer.Int64 writes its bits.
	Generation uint64
	ReadAt     Time
	Failure    string
	Answer     Answer
}

// ProductionCheck is record.ProductionCheck with the fields the production term and
// ReplacedAssessment read.
type ProductionCheck struct {
	Repo     string
	Number   int64
	MergeSHA string
	ClosedAt *Time
	Outcome  string
	// Generation is a uint64, written as Writer.Int64 writes its bits.
	Generation uint64
	RelookSeq  int64
}

// Defect is record.Defect with the fields the close reads.
type Defect struct {
	ID                    int64
	Kind                  string
	Check                 string
	MergedAt, WithdrawnAt *Time
}

// Facts is record.CloseFacts as the judge reads it: every field, in Go's order, which is
// Rules.Facts' order.
type Facts struct {
	Repo                  string
	Merge                 Merge
	Merges                []Merge
	Renames               []Rename
	Entered               Time
	EnteredGeneration     uint64
	Beneath, OpenChildren []string
	PullRequests          []record.HeldPullRequest
	Read                  *CheckRead
	Generation            uint64
	Production            []ProductionCheck
	ProductionOn          bool
	Defects               []Defect
	OpenChange            bool
	FollowsNumber         int64
	FollowsRepo           string
	Told                  []string
	Unmerged              []record.UnmergedHead
	Carried               Merge
}

// FactsOf is f as the judge reads it.
func FactsOf(f record.CloseFacts) Facts {
	facts := Facts{Repo: f.Repo, Merge: mergeOf(f.Merge), Entered: TimeOf(f.Entered), EnteredGeneration: f.EnteredGeneration,
		Beneath: f.Beneath, OpenChildren: f.OpenChildren, PullRequests: f.PullRequests, Generation: f.Generation,
		ProductionOn: f.ProductionOn, OpenChange: f.OpenChange, FollowsNumber: int64(f.NextChangeFollows),
		FollowsRepo: f.NextChangeFollowsRepo, Told: f.Told, Unmerged: f.Unmerged, Carried: mergeOf(f.Carried)}
	for _, m := range f.Merges {
		facts.Merges = append(facts.Merges, mergeOf(m))
	}
	for _, pair := range f.Renames.Pairs() {
		facts.Renames = append(facts.Renames, Rename{From: pair.From.String(), To: pair.To.String()})
	}
	if f.Read != nil {
		facts.Read = &CheckRead{Generation: f.Read.Generation, ReadAt: TimeOf(f.Read.ReadAt), Failure: f.Read.Failure,
			Answer: AnswerOf(f.Read.Answer)}
	}
	for _, c := range f.Production {
		check := ProductionCheck{Repo: c.Repo, Number: int64(c.Number), MergeSHA: c.MergeSHA, Outcome: string(c.Outcome),
			Generation: c.Generation, RelookSeq: c.RelookSeq}
		if c.ClosedAt != nil {
			at := TimeOf(*c.ClosedAt)
			check.ClosedAt = &at
		}
		facts.Production = append(facts.Production, check)
	}
	for _, d := range f.Defects {
		defect := Defect{ID: d.ID, Kind: string(d.Kind), Check: d.Check}
		if d.MergedAt != nil {
			at := TimeOf(*d.MergedAt)
			defect.MergedAt = &at
		}
		if d.WithdrawnAt != nil {
			at := TimeOf(*d.WithdrawnAt)
			defect.WithdrawnAt = &at
		}
		facts.Defects = append(facts.Defects, defect)
	}
	return facts
}

func mergeOf(m record.Merge) Merge {
	return Merge{Number: int64(m.Number), Head: m.Head, SHA: m.SHA, Base: m.Base, Repo: m.Repo,
		MergedAt: TimeOf(m.MergedAt)}
}

// AnswerOf is a stored read's answer as the close reads it (record.DecodeCheckAnswer): absent where
// it is empty or json.Unmarshal refuses it, null where it is JSON null, decoded otherwise.
func AnswerOf(stored json.RawMessage) Answer {
	if string(bytes.TrimSpace(stored)) == "null" {
		return Answer{Kind: AnswerNull}
	}
	answer, ok := record.DecodeCheckAnswer(stored)
	if !ok {
		return Answer{Kind: AnswerAbsent}
	}
	read := CheckReadAnswer{Results: checksOf(answer.Results.Checks)}
	if answer.AtMergeHead != nil {
		checks := checksOf(answer.AtMergeHead.Checks)
		read.AtMergeHead = &checks
	}
	if a := answer.Approval; a != nil {
		read.Approval = &CheckApproval{Version: int64(a.Version), Approved: blocksOf(a.Approved), Current: blocksOf(a.Current)}
	}
	for _, m := range answer.MergeAncestry {
		read.MergeAncestry = append(read.MergeAncestry, MergeAncestry(m))
	}
	return Answer{Kind: AnswerDecoded, Decoded: &read}
}

func checksOf(checks []dispatch.CheckBlock) []CheckBlock {
	var out []CheckBlock
	for _, c := range checks {
		block := CheckBlock{BlockID: c.BlockID, When: c.When, Branches: c.Branches, CIRepo: c.CIRepo,
			PassStands: PassStands{Answer: c.PassStands.Answer, Reason: c.PassStands.Reason,
				Results: c.PassStands.Results, Commit: c.PassStands.Commit}}
		for _, b := range c.ComparedWith {
			block.ComparedWith = append(block.ComparedWith, basisOf(b))
		}
		for _, s := range c.PassStands.Subjects {
			block.PassStands.Subjects = append(block.PassStands.Subjects, PassStandsSubject{Basis: basisOf(s.Basis),
				Answer: s.Answer, Reason: s.Reason, Results: s.Results})
		}
		out = append(out, block)
	}
	return out
}

func basisOf(b dispatch.CheckBasis) CheckBasis {
	return CheckBasis{Kind: b.Kind, Repo: b.Repo, Commit: b.Commit, Branch: b.Branch, MergeCommit: b.MergeCommit,
		Merged: b.Merged}
}

func blocksOf(blocks []dispatch.DocumentBlock) []DocumentBlock {
	var out []DocumentBlock
	for _, b := range blocks {
		block := DocumentBlock{ID: b.ID, Type: b.Type, Text: b.Text}
		for name, value := range b.Attributes {
			block.Attributes = append(block.Attributes, Attribute{Name: name, Value: value})
		}
		slices.SortFunc(block.Attributes, func(a, b Attribute) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, block)
	}
	return out
}

// EncodeFacts is the copy's encoding of f.
func EncodeFacts(f record.CloseFacts) []byte {
	var w leancodec.Writer
	PutFacts(&w, FactsOf(f))
	return w.Bytes()
}

// DecodeWait reads the copy's encoding of a wait.
func DecodeWait(b []byte) (record.CloseWait, error) {
	r := leancodec.NewReader(b)
	wait := GetWait(r)
	return wait, r.Done()
}

// DecodeDone reads the copy's encoding of whether a wait is done.
func DecodeDone(b []byte) (bool, error) {
	r := leancodec.NewReader(b)
	done := r.Bool()
	return done, r.Done()
}

/* The writers, in Cores/Close/Codec.lean's order. */

func PutTime(w *leancodec.Writer, t Time) {
	w.Int64(t.Sec)
	w.Int64(t.Nsec)
}

func putOption[T any](w *leancodec.Writer, x *T, put func(*leancodec.Writer, T)) {
	w.Bool(x != nil)
	if x != nil {
		put(w, *x)
	}
}

func PutMerge(w *leancodec.Writer, m Merge) {
	w.Int64(m.Number)
	w.String(m.Head)
	w.String(m.SHA)
	w.String(m.Base)
	w.String(m.Repo)
	PutTime(w, m.MergedAt)
}

func PutRename(w *leancodec.Writer, r Rename) {
	w.String(r.From)
	w.String(r.To)
}

func PutCheckBasis(w *leancodec.Writer, b CheckBasis) {
	w.String(b.Kind)
	w.String(b.Repo)
	w.String(b.Commit)
	w.String(b.Branch)
	w.String(b.MergeCommit)
	w.Bool(b.Merged)
}

func PutPassStandsSubject(w *leancodec.Writer, s PassStandsSubject) {
	PutCheckBasis(w, s.Basis)
	w.String(s.Answer)
	w.String(s.Reason)
	leancodec.List(w, s.Results, (*leancodec.Writer).String)
}

func PutPassStands(w *leancodec.Writer, s PassStands) {
	w.String(s.Answer)
	w.String(s.Reason)
	leancodec.List(w, s.Subjects, PutPassStandsSubject)
	leancodec.List(w, s.Results, (*leancodec.Writer).String)
	w.String(s.Commit)
}

func PutCheckBlock(w *leancodec.Writer, c CheckBlock) {
	w.String(c.BlockID)
	w.String(c.When)
	leancodec.List(w, c.Branches, (*leancodec.Writer).String)
	w.String(c.CIRepo)
	leancodec.List(w, c.ComparedWith, PutCheckBasis)
	PutPassStands(w, c.PassStands)
}

func PutAttribute(w *leancodec.Writer, a Attribute) {
	w.String(a.Name)
	w.String(a.Value)
}

func PutDocumentBlock(w *leancodec.Writer, b DocumentBlock) {
	w.String(b.ID)
	w.String(b.Type)
	leancodec.List(w, b.Attributes, PutAttribute)
	w.String(b.Text)
}

func PutCheckApproval(w *leancodec.Writer, a CheckApproval) {
	w.Int64(a.Version)
	leancodec.List(w, a.Approved, PutDocumentBlock)
	leancodec.List(w, a.Current, PutDocumentBlock)
}

func PutMergeAncestry(w *leancodec.Writer, m MergeAncestry) {
	w.String(m.Repo)
	w.String(m.Base)
	w.String(m.RecordedMerge)
	w.String(m.BasisMerge)
}

func putCheckBlocks(w *leancodec.Writer, checks []CheckBlock) {
	leancodec.List(w, checks, PutCheckBlock)
}

func PutCheckReadAnswer(w *leancodec.Writer, a CheckReadAnswer) {
	putCheckBlocks(w, a.Results)
	putOption(w, a.AtMergeHead, putCheckBlocks)
	putOption(w, a.Approval, PutCheckApproval)
	leancodec.List(w, a.MergeAncestry, PutMergeAncestry)
}

// PutAnswer writes a's constructor as a count (AnswerAbsent, AnswerNull, AnswerDecoded), then
// the decoded answer.
func PutAnswer(w *leancodec.Writer, a Answer) {
	w.Len(a.Kind)
	if a.Kind == AnswerDecoded {
		PutCheckReadAnswer(w, *a.Decoded)
	}
}

func PutCheckRead(w *leancodec.Writer, r CheckRead) {
	w.Int64(int64(r.Generation))
	PutTime(w, r.ReadAt)
	w.String(r.Failure)
	PutAnswer(w, r.Answer)
}

func PutHeldPullRequest(w *leancodec.Writer, p record.HeldPullRequest) {
	w.String(p.Repo)
	w.Int64(int64(p.Number))
	w.String(string(p.Hold))
}

func PutProductionCheck(w *leancodec.Writer, c ProductionCheck) {
	w.String(c.Repo)
	w.Int64(c.Number)
	w.String(c.MergeSHA)
	putOption(w, c.ClosedAt, PutTime)
	w.String(c.Outcome)
	w.Int64(int64(c.Generation))
	w.Int64(c.RelookSeq)
}

func PutDefect(w *leancodec.Writer, d Defect) {
	w.Int64(d.ID)
	w.String(d.Kind)
	w.String(d.Check)
	putOption(w, d.MergedAt, PutTime)
	putOption(w, d.WithdrawnAt, PutTime)
}

func PutFacts(w *leancodec.Writer, f Facts) {
	w.String(f.Repo)
	PutMerge(w, f.Merge)
	leancodec.List(w, f.Merges, PutMerge)
	leancodec.List(w, f.Renames, PutRename)
	PutTime(w, f.Entered)
	w.Int64(int64(f.EnteredGeneration))
	leancodec.List(w, f.Beneath, (*leancodec.Writer).String)
	leancodec.List(w, f.OpenChildren, (*leancodec.Writer).String)
	leancodec.List(w, f.PullRequests, PutHeldPullRequest)
	putOption(w, f.Read, PutCheckRead)
	w.Int64(int64(f.Generation))
	leancodec.List(w, f.Production, PutProductionCheck)
	w.Bool(f.ProductionOn)
	leancodec.List(w, f.Defects, PutDefect)
	w.Bool(f.OpenChange)
	w.Int64(f.FollowsNumber)
	w.String(f.FollowsRepo)
	leancodec.List(w, f.Told, (*leancodec.Writer).String)
	leancodec.List(w, f.Unmerged, PutUnmergedHead)
	PutMerge(w, f.Carried)
}

func PutUnmergedHead(w *leancodec.Writer, u record.UnmergedHead) {
	w.String(u.Task)
	w.String(u.Head)
}

func PutCheckWait(w *leancodec.Writer, c record.CheckWait) {
	w.String(c.Check)
	w.String(string(c.State))
	w.String(c.Answer)
	w.String(c.Reason)
	w.String(c.Result)
	w.String(c.Commit)
}

func PutWait(w *leancodec.Writer, c record.CloseWait) {
	leancodec.List(w, c.Beneath, (*leancodec.Writer).String)
	leancodec.List(w, c.OpenChildren, (*leancodec.Writer).String)
	leancodec.List(w, c.PullRequests, PutHeldPullRequest)
	leancodec.List(w, c.Checks, PutCheckWait)
	leancodec.List(w, c.Unlisted, (*leancodec.Writer).String)
	w.Bool(c.Unapproved)
	w.Bool(c.Unread)
	w.String(c.Production)
	leancodec.List(w, c.Defects, (*leancodec.Writer).String)
	leancodec.List(w, c.Requests, (*leancodec.Writer).String)
	w.Bool(c.OpenChange)
	leancodec.List(w, c.Tell, (*leancodec.Writer).String)
	leancodec.List(w, c.Told, (*leancodec.Writer).String)
	leancodec.List(w, c.Unmerged, PutUnmergedHead)
}

/* The readers, each the inverse of its writer; a list of no element reads as nil. */

func GetTime(r *leancodec.Reader) Time { return Time{Sec: r.Int64(), Nsec: r.Int64()} }

func getOption[T any](r *leancodec.Reader, get func(*leancodec.Reader) T) *T {
	if !r.Bool() {
		return nil
	}
	x := get(r)
	return &x
}

func GetMerge(r *leancodec.Reader) Merge {
	return Merge{Number: r.Int64(), Head: r.String(), SHA: r.String(), Base: r.String(), Repo: r.String(),
		MergedAt: GetTime(r)}
}

func GetRename(r *leancodec.Reader) Rename { return Rename{From: r.String(), To: r.String()} }

func GetCheckBasis(r *leancodec.Reader) CheckBasis {
	return CheckBasis{Kind: r.String(), Repo: r.String(), Commit: r.String(), Branch: r.String(),
		MergeCommit: r.String(), Merged: r.Bool()}
}

func GetPassStandsSubject(r *leancodec.Reader) PassStandsSubject {
	return PassStandsSubject{Basis: GetCheckBasis(r), Answer: r.String(), Reason: r.String(),
		Results: leancodec.ReadList(r, (*leancodec.Reader).String)}
}

func GetPassStands(r *leancodec.Reader) PassStands {
	return PassStands{Answer: r.String(), Reason: r.String(), Subjects: leancodec.ReadList(r, GetPassStandsSubject),
		Results: leancodec.ReadList(r, (*leancodec.Reader).String), Commit: r.String()}
}

func GetCheckBlock(r *leancodec.Reader) CheckBlock {
	return CheckBlock{BlockID: r.String(), When: r.String(), Branches: leancodec.ReadList(r, (*leancodec.Reader).String),
		CIRepo: r.String(), ComparedWith: leancodec.ReadList(r, GetCheckBasis), PassStands: GetPassStands(r)}
}

func GetAttribute(r *leancodec.Reader) Attribute {
	return Attribute{Name: r.String(), Value: r.String()}
}

func GetDocumentBlock(r *leancodec.Reader) DocumentBlock {
	return DocumentBlock{ID: r.String(), Type: r.String(), Attributes: leancodec.ReadList(r, GetAttribute),
		Text: r.String()}
}

func GetCheckApproval(r *leancodec.Reader) CheckApproval {
	return CheckApproval{Version: r.Int64(), Approved: leancodec.ReadList(r, GetDocumentBlock),
		Current: leancodec.ReadList(r, GetDocumentBlock)}
}

func GetMergeAncestry(r *leancodec.Reader) MergeAncestry {
	return MergeAncestry{Repo: r.String(), Base: r.String(), RecordedMerge: r.String(), BasisMerge: r.String()}
}

func getCheckBlocks(r *leancodec.Reader) []CheckBlock { return leancodec.ReadList(r, GetCheckBlock) }

func GetCheckReadAnswer(r *leancodec.Reader) CheckReadAnswer {
	return CheckReadAnswer{Results: getCheckBlocks(r), AtMergeHead: getOption(r, getCheckBlocks),
		Approval: getOption(r, GetCheckApproval), MergeAncestry: leancodec.ReadList(r, GetMergeAncestry)}
}

// GetAnswer reads PutAnswer's encoding: a decoded answer follows AnswerDecoded alone.
func GetAnswer(r *leancodec.Reader) Answer {
	a := Answer{Kind: r.Len()}
	if a.Kind == AnswerDecoded {
		decoded := GetCheckReadAnswer(r)
		a.Decoded = &decoded
	}
	return a
}

func GetCheckRead(r *leancodec.Reader) CheckRead {
	return CheckRead{Generation: uint64(r.Int64()), ReadAt: GetTime(r), Failure: r.String(), Answer: GetAnswer(r)}
}

func GetHeldPullRequest(r *leancodec.Reader) record.HeldPullRequest {
	return record.HeldPullRequest{Repo: r.String(), Number: int(r.Int64()), Hold: record.PullRequestHold(r.String())}
}

func GetProductionCheck(r *leancodec.Reader) ProductionCheck {
	return ProductionCheck{Repo: r.String(), Number: r.Int64(), MergeSHA: r.String(), ClosedAt: getOption(r, GetTime),
		Outcome: r.String(), Generation: uint64(r.Int64()), RelookSeq: r.Int64()}
}

func GetDefect(r *leancodec.Reader) Defect {
	return Defect{ID: r.Int64(), Kind: r.String(), Check: r.String(), MergedAt: getOption(r, GetTime),
		WithdrawnAt: getOption(r, GetTime)}
}

func GetFacts(r *leancodec.Reader) Facts {
	return Facts{Repo: r.String(), Merge: GetMerge(r), Merges: leancodec.ReadList(r, GetMerge),
		Renames: leancodec.ReadList(r, GetRename), Entered: GetTime(r), EnteredGeneration: uint64(r.Int64()),
		Beneath: leancodec.ReadList(r, (*leancodec.Reader).String), OpenChildren: leancodec.ReadList(r, (*leancodec.Reader).String),
		PullRequests: leancodec.ReadList(r, GetHeldPullRequest), Read: getOption(r, GetCheckRead),
		Generation: uint64(r.Int64()), Production: leancodec.ReadList(r, GetProductionCheck), ProductionOn: r.Bool(),
		Defects: leancodec.ReadList(r, GetDefect), OpenChange: r.Bool(), FollowsNumber: r.Int64(), FollowsRepo: r.String(),
		Told: leancodec.ReadList(r, (*leancodec.Reader).String), Unmerged: leancodec.ReadList(r, GetUnmergedHead), Carried: GetMerge(r)}
}

func GetUnmergedHead(r *leancodec.Reader) record.UnmergedHead {
	return record.UnmergedHead{Task: r.String(), Head: r.String()}
}

func GetCheckWait(r *leancodec.Reader) record.CheckWait {
	return record.CheckWait{Check: r.String(), State: record.CheckState(r.String()), Answer: r.String(),
		Reason: r.String(), Result: r.String(), Commit: r.String()}
}

func GetWait(r *leancodec.Reader) record.CloseWait {
	strs := func(r *leancodec.Reader) []string { return leancodec.ReadList(r, (*leancodec.Reader).String) }
	return record.CloseWait{Beneath: strs(r), OpenChildren: strs(r), PullRequests: leancodec.ReadList(r, GetHeldPullRequest),
		Checks: leancodec.ReadList(r, GetCheckWait), Unlisted: strs(r), Unapproved: r.Bool(), Unread: r.Bool(),
		Production: r.String(), Defects: strs(r), Requests: strs(r), OpenChange: r.Bool(), Tell: strs(r), Told: strs(r),
		Unmerged: leancodec.ReadList(r, GetUnmergedHead)}
}

/* The marks of Cores/Close/Codec.lean, as Cores/Codec.lean places them. */

func markStrings(place int64, xs []string) []string {
	return leancodec.MarkList(place, xs, leancodec.MarkString)
}

func markOption[T any](place int64, x *T, mark func(int64, T) T) *T {
	if x == nil {
		return nil
	}
	marked := mark(place, *x)
	return &marked
}

func MarkTime(p int64, t Time) Time {
	return Time{Sec: leancodec.MarkInt64(p+1, t.Sec), Nsec: leancodec.MarkInt64(p+2, t.Nsec)}
}

func MarkMerge(p int64, m Merge) Merge {
	return Merge{Number: leancodec.MarkInt64(p+1, m.Number), Head: leancodec.MarkString(p+2, m.Head),
		SHA: leancodec.MarkString(p+3, m.SHA), Base: leancodec.MarkString(p+4, m.Base),
		Repo: leancodec.MarkString(p+5, m.Repo), MergedAt: MarkTime(p+6, m.MergedAt)}
}

func MarkRename(p int64, r Rename) Rename {
	return Rename{From: leancodec.MarkString(p+1, r.From), To: leancodec.MarkString(p+2, r.To)}
}

func MarkCheckBasis(p int64, b CheckBasis) CheckBasis {
	return CheckBasis{Kind: leancodec.MarkString(p+1, b.Kind), Repo: leancodec.MarkString(p+2, b.Repo),
		Commit: leancodec.MarkString(p+3, b.Commit), Branch: leancodec.MarkString(p+4, b.Branch),
		MergeCommit: leancodec.MarkString(p+5, b.MergeCommit), Merged: leancodec.MarkBool(p+6, b.Merged)}
}

func MarkPassStandsSubject(p int64, s PassStandsSubject) PassStandsSubject {
	return PassStandsSubject{Basis: MarkCheckBasis(p+1, s.Basis), Answer: leancodec.MarkString(p+2, s.Answer),
		Reason: leancodec.MarkString(p+3, s.Reason), Results: markStrings(p+4, s.Results)}
}

func MarkPassStands(p int64, s PassStands) PassStands {
	return PassStands{Answer: leancodec.MarkString(p+1, s.Answer), Reason: leancodec.MarkString(p+2, s.Reason),
		Subjects: leancodec.MarkList(p+3, s.Subjects, MarkPassStandsSubject), Results: markStrings(p+4, s.Results),
		Commit: leancodec.MarkString(p+5, s.Commit)}
}

func MarkCheckBlock(p int64, c CheckBlock) CheckBlock {
	return CheckBlock{BlockID: leancodec.MarkString(p+1, c.BlockID), When: leancodec.MarkString(p+2, c.When),
		Branches: markStrings(p+3, c.Branches), CIRepo: leancodec.MarkString(p+4, c.CIRepo),
		ComparedWith: leancodec.MarkList(p+5, c.ComparedWith, MarkCheckBasis), PassStands: MarkPassStands(p+6, c.PassStands)}
}

func MarkAttribute(p int64, a Attribute) Attribute {
	return Attribute{Name: leancodec.MarkString(p+1, a.Name), Value: leancodec.MarkString(p+2, a.Value)}
}

func MarkDocumentBlock(p int64, b DocumentBlock) DocumentBlock {
	return DocumentBlock{ID: leancodec.MarkString(p+1, b.ID), Type: leancodec.MarkString(p+2, b.Type),
		Attributes: leancodec.MarkList(p+3, b.Attributes, MarkAttribute), Text: leancodec.MarkString(p+4, b.Text)}
}

func MarkCheckApproval(p int64, a CheckApproval) CheckApproval {
	return CheckApproval{Version: leancodec.MarkInt64(p+1, a.Version),
		Approved: leancodec.MarkList(p+2, a.Approved, MarkDocumentBlock), Current: leancodec.MarkList(p+3, a.Current, MarkDocumentBlock)}
}

func MarkMergeAncestry(p int64, m MergeAncestry) MergeAncestry {
	return MergeAncestry{Repo: leancodec.MarkString(p+1, m.Repo), Base: leancodec.MarkString(p+2, m.Base),
		RecordedMerge: leancodec.MarkString(p+3, m.RecordedMerge), BasisMerge: leancodec.MarkString(p+4, m.BasisMerge)}
}

func markCheckBlocks(p int64, checks []CheckBlock) []CheckBlock {
	return leancodec.MarkList(p, checks, MarkCheckBlock)
}

func MarkCheckReadAnswer(p int64, a CheckReadAnswer) CheckReadAnswer {
	return CheckReadAnswer{Results: markCheckBlocks(p+1, a.Results), AtMergeHead: markOption(p+2, a.AtMergeHead, markCheckBlocks),
		Approval: markOption(p+3, a.Approval, MarkCheckApproval), MergeAncestry: leancodec.MarkList(p+4, a.MergeAncestry, MarkMergeAncestry)}
}

// MarkAnswer marks a decoded answer at p+1; the other constructors carry nothing to mark.
func MarkAnswer(p int64, a Answer) Answer {
	if a.Kind == AnswerDecoded {
		a.Decoded = markOption(p+1, a.Decoded, MarkCheckReadAnswer)
	}
	return a
}

func MarkCheckRead(p int64, r CheckRead) CheckRead {
	return CheckRead{Generation: markUint64(p+1, r.Generation), ReadAt: MarkTime(p+2, r.ReadAt),
		Failure: leancodec.MarkString(p+3, r.Failure), Answer: MarkAnswer(p+4, r.Answer)}
}

func MarkHeldPullRequest(p int64, h record.HeldPullRequest) record.HeldPullRequest {
	return record.HeldPullRequest{Repo: leancodec.MarkString(p+1, h.Repo), Number: int(leancodec.MarkInt64(p+2, int64(h.Number))),
		Hold: record.PullRequestHold(leancodec.MarkString(p+3, string(h.Hold)))}
}

func markUint64(p int64, v uint64) uint64 { return v + uint64(p) }

func MarkProductionCheck(p int64, c ProductionCheck) ProductionCheck {
	return ProductionCheck{Repo: leancodec.MarkString(p+1, c.Repo), Number: leancodec.MarkInt64(p+2, c.Number),
		MergeSHA: leancodec.MarkString(p+3, c.MergeSHA), ClosedAt: markOption(p+4, c.ClosedAt, MarkTime),
		Outcome: leancodec.MarkString(p+5, c.Outcome), Generation: markUint64(p+6, c.Generation),
		RelookSeq: leancodec.MarkInt64(p+7, c.RelookSeq)}
}

func MarkDefect(p int64, d Defect) Defect {
	return Defect{ID: leancodec.MarkInt64(p+1, d.ID), Kind: leancodec.MarkString(p+2, d.Kind), Check: leancodec.MarkString(p+3, d.Check),
		MergedAt: markOption(p+4, d.MergedAt, MarkTime), WithdrawnAt: markOption(p+5, d.WithdrawnAt, MarkTime)}
}

func MarkFacts(p int64, f Facts) Facts {
	return Facts{Repo: leancodec.MarkString(p+1, f.Repo), Merge: MarkMerge(p+2, f.Merge),
		Merges: leancodec.MarkList(p+3, f.Merges, MarkMerge), Renames: leancodec.MarkList(p+4, f.Renames, MarkRename),
		Entered: MarkTime(p+5, f.Entered), EnteredGeneration: markUint64(p+6, f.EnteredGeneration),
		Beneath: markStrings(p+7, f.Beneath), OpenChildren: markStrings(p+8, f.OpenChildren),
		PullRequests: leancodec.MarkList(p+9, f.PullRequests, MarkHeldPullRequest), Read: markOption(p+10, f.Read, MarkCheckRead),
		Generation: markUint64(p+11, f.Generation), Production: leancodec.MarkList(p+12, f.Production, MarkProductionCheck),
		ProductionOn: leancodec.MarkBool(p+13, f.ProductionOn), Defects: leancodec.MarkList(p+14, f.Defects, MarkDefect),
		OpenChange: leancodec.MarkBool(p+15, f.OpenChange), FollowsNumber: leancodec.MarkInt64(p+16, f.FollowsNumber),
		FollowsRepo: leancodec.MarkString(p+17, f.FollowsRepo), Told: markStrings(p+18, f.Told),
		Unmerged: leancodec.MarkList(p+19, f.Unmerged, MarkUnmergedHead), Carried: MarkMerge(p+20, f.Carried)}
}

func MarkUnmergedHead(p int64, u record.UnmergedHead) record.UnmergedHead {
	return record.UnmergedHead{Task: leancodec.MarkString(p+1, u.Task), Head: leancodec.MarkString(p+2, u.Head)}
}

func MarkCheckWait(p int64, c record.CheckWait) record.CheckWait {
	return record.CheckWait{Check: leancodec.MarkString(p+1, c.Check), State: record.CheckState(leancodec.MarkString(p+2, string(c.State))),
		Answer: leancodec.MarkString(p+3, c.Answer), Reason: leancodec.MarkString(p+4, c.Reason),
		Result: leancodec.MarkString(p+5, c.Result), Commit: leancodec.MarkString(p+6, c.Commit)}
}

func MarkWait(p int64, c record.CloseWait) record.CloseWait {
	return record.CloseWait{Beneath: markStrings(p+1, c.Beneath), OpenChildren: markStrings(p+2, c.OpenChildren),
		PullRequests: leancodec.MarkList(p+3, c.PullRequests, MarkHeldPullRequest),
		Checks:       leancodec.MarkList(p+4, c.Checks, MarkCheckWait), Unlisted: markStrings(p+5, c.Unlisted),
		Unapproved: leancodec.MarkBool(p+6, c.Unapproved), Unread: leancodec.MarkBool(p+7, c.Unread),
		Production: leancodec.MarkString(p+8, c.Production), Defects: markStrings(p+9, c.Defects),
		Requests: markStrings(p+10, c.Requests), OpenChange: leancodec.MarkBool(p+11, c.OpenChange),
		Tell: markStrings(p+12, c.Tell), Told: markStrings(p+13, c.Told),
		Unmerged: leancodec.MarkList(p+14, c.Unmerged, MarkUnmergedHead)}
}

/* The rune spans of the judge's kinds JudgeRunes and JudgeRunesBrokenTable. */

// RuneAnswer is one rune's answers: unicode.ToLower, unicode.ToUpper, unicode.SimpleFold and
// unicode.IsSpace.
type RuneAnswer struct {
	Lower, Upper, Fold int64
	Space              bool
}

// EncodeRuneSpan is the copy's encoding of the runes start to start+count-1.
func EncodeRuneSpan(start, count int64) []byte {
	var w leancodec.Writer
	w.Int64(start)
	w.Int64(count)
	return w.Bytes()
}

// DecodeRuneAnswers reads the copy's answers for a span.
func DecodeRuneAnswers(b []byte) ([]RuneAnswer, error) {
	r := leancodec.NewReader(b)
	answers := leancodec.ReadList(r, func(r *leancodec.Reader) RuneAnswer {
		return RuneAnswer{Lower: r.Int64(), Upper: r.Int64(), Fold: r.Int64(), Space: r.Bool()}
	})
	return answers, r.Done()
}
