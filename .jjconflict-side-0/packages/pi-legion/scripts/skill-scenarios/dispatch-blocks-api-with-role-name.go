// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the role-name
// glue through which dispatch-blocks.go refuses an upload of a file or an image under the name of
// an issue's document that plays a role as Dispatch's upload route refuses it, the form for a
// commit whose api package declares fileUnderRoleNameRefusal(target artifactTarget, kind, name
// string, found *model.Artifact, minted string) error. dispatch-blocks-glue.ts declarationsOf
// reads that declaration in the checkout the program is built in, roleNameGlue chooses this form
// by it, and dispatch-blocks.ts buildDispatchBlocks adds this form to the api package
// (`go build -overlay`); dispatch-blocks-api-without-role-name.go is the other form. It holds the
// call of Dispatch's own refusal alone.

package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// SkillScenariosRoleNameRefusal is fileUnderRoleNameRefusal's answer for an upload of kind under
// name on issue key, given found, the artifact the name or the slug finds, or nil, and minted, the
// slug a new artifact takes: the refusal, or nil where the route refuses nothing. Its target names
// the issue alone: of artifactTarget, fileUnderRoleNameRefusal and documentRole read IssueKey and
// no other member.
func SkillScenariosRoleNameRefusal(key, kind, name string, found *model.Artifact, minted string) error {
	return fileUnderRoleNameRefusal(artifactTarget{IssueKey: &key}, kind, name, found, minted)
}
