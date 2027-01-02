package agreements

import "github.com/cybermonklabs/legion/dispatch/internal/model"

// OnAnswers is the relation of the agreements with answers, for a from clause.
const OnAnswers = `(select login, ask_id, answer_event_id, answer_at, agreed_at, token_id, session from agreements where ask_id is not null)`

// OnDecisions is the relation of the agreements with decisions, for a from clause.
const OnDecisions = `(select login, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session from agreements where artifact_id is not null)`

const asJSON = `jsonb_build_object('login', held.login, 'token_id', held.token_id, 'session', held.session, 'at', held.agreed_at,
	'text_sha256', coalesce(held.text_sha256, ''), 'changed_version', coalesce(held.changed_version, 0))`

// Standing is the agreements with a decision as one JSON value, the newest first. Its arguments are SQL expressions.
func Standing(artifact, block string) string {
	return `(select coalesce(jsonb_agg(` + asJSON + ` order by held.agreed_at desc, held.id desc), '[]')
		from agreements held where held.artifact_id = ` + artifact + ` and held.block_id = ` + block + `)`
}

// Keep is the agreement with that decision in the form of the API.
func (a Agreement) Keep(artifactID, blockID string) model.DecisionKeep {
	return model.DecisionKeep{
		ArtifactID: artifactID, BlockID: blockID, KeptBy: a.Login, KeptAt: a.At, TextSHA256: a.TextSHA256, ChangedVersion: a.ChangedVersion,
	}
}

// Kept is the newest agreement with the words of that sum, or the newest of all.
func Kept(standing []Agreement, textSHA256 string) *Agreement {
	for index := range standing {
		if textSHA256 != "" && standing[index].TextSHA256 == textSHA256 {
			return &standing[index]
		}
	}
	if len(standing) == 0 {
		return nil
	}
	return &standing[0]
}
