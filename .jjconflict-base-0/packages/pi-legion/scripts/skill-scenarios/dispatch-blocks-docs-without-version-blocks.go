package docs

import "github.com/sjawhar/envoy/internal/dispatch/model"

func SkillScenariosVersionBlocks(_, stored string) (string, []model.ArtifactBlock, bool, error) {
	return stored, nil, false, nil
}
