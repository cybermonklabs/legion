package requests

import "slices"

// Purpose is the stated use the model judge classifies one key's request as, which the key's row
// keeps (request_secrets.judge_purpose): ordinary, the one use the judge's verdict decides, or a
// reserved approval act, which goes to the key's person whatever the verdict.
type Purpose string

// The purposes the judge may answer, and the only ones a key's row holds.
const (
	// PurposeOrdinary is every use but a reserved approval act.
	PurposeOrdinary Purpose = "ordinary"
	// PurposeSeedApproval is a credential that will approve a seed run.
	PurposeSeedApproval Purpose = "seed-approval"
	// PurposeRootPRApproval is a credential that will approve a pull request that changes root/.
	PurposeRootPRApproval Purpose = "root-pr-approval"
)

// purposes is every Purpose, ordinary first, as a fixed array no other package can write. The
// judge's answer schema builds its enum from it through Purposes (judge.finalSchema); the judge's
// reading of an answer (judge.Model.Ask), its handover cause (judge.Runner.finish) and this
// package's reading of a result (normalKeyResult) read it through Known and IsReserved. So a
// purpose added here reaches all four, and is reserved unless it is ordinary. Two places name the
// same three by hand, and a new purpose must be written into each: the migration's CHECK on
// request_secrets.judge_purpose, and the judge's system prompt (judge.systemPrompt in
// judge/model.go), in its definition of each purpose and in its list "one of ordinary,
// seed-approval and root-pr-approval".
var purposes = [...]Purpose{PurposeOrdinary, PurposeSeedApproval, PurposeRootPRApproval}

// Purposes is a copy of every Purpose, ordinary first, so no caller's write to it changes the set.
func Purposes() []Purpose { return slices.Clone(purposes[:]) }

// Known reports whether p is one of Purposes. A missing or unknown purpose is no answer of the
// judge's, and decides nothing.
func (p Purpose) Known() bool { return slices.Contains(purposes[:], p) }

// IsReserved reports whether p is a reserved approval act: a known purpose other than ordinary,
// which the broker hands to the key's person whatever the judge's verdict.
func (p Purpose) IsReserved() bool { return p.Known() && p != PurposeOrdinary }

// KeyVerdict is the verdict the machine takes r for (normalKeyResult): r.Verdict, grant or deny,
// for an ordinary purpose and no error, and "none" for every other result, a model fault and a
// reserved purpose among them, which decides nothing and leaves the key to its person. The judge
// names a result a refusal or an approval in its log lines by it.
func (r JudgeKeyResult) KeyVerdict() string {
	verdict, _ := normalKeyResult(r)
	return verdict
}
