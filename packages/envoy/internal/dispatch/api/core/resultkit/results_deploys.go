package resultkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DeployRecorderRow struct {
	Repo, Program string `json:"-" dispatch:"private"`
}

type DeployRecorderOwner struct {
	Service, Session string `json:"-" dispatch:"private"`
}

// DeployRecorderRows names the one verified workflow and session allowed to write each row.
// Its zero value grants nothing.
type DeployRecorderRows map[DeployRecorderRow]DeployRecorderOwner

func (rows DeployRecorderRows) allows(actor model.Actor, repo, program string) bool {
	owner, ok := rows[DeployRecorderRow{repo, program}]
	return ok && actor.Proven && actor.Service != nil && *actor.Service == owner.Service && actor.ID == owner.Session
}

func (rows DeployRecorderRows) Refusal(actor model.Actor, repo, program string) error {
	if actor.Credential != nil && actor.Credential.DeploysOnly && !rows.allows(actor, repo, program) {
		return wirekit.Errorf(apicode.DeploysOnlyToken, "the deploy token cannot record this repository and program")
	}
	return nil
}

func (rows DeployRecorderRows) ReceiptRefusal(actor model.Actor, repo, program string) error {
	if !rows.allows(actor, repo, program) {
		return wirekit.Errorf(apicode.DeployReceiptForbidden,
			"only this repository and program's configured deploy recorder records an Apply receipt")
	}
	return nil
}
