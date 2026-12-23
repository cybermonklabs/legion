// This file is the skill-scenario rig's, not Dispatch's: the form of the upload-precondition glue
// for a commit whose api package's artifactUploadInput declares precondition, which
// dispatch-blocks-glue.ts selects from that declaration (UPLOAD_PRECONDITION_GLUE_SOURCES).
// SkillScenariosReadUpload reads the member through it.

package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

func skillScenariosUploadPrecondition(input artifactUploadInput) *model.EditPrecondition {
	return input.precondition
}
