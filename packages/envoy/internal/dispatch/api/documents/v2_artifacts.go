package documents

import (
	"slices"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func artifactsNamed(ids []string, filters artifactFilters) ArtifactList {
	var list ArtifactList
	list.Where("id = any(" + list.Argument(ids) + "::uuid[])")
	if !filters.includeDeleted {
		list.Live()
	}
	return list
}

func namedArtifactIDs(named []string) ([]string, error) {
	if slices.Contains(named, "") {
		return nil, core.InputErrorf("ids", apicode.InvalidInput, "ids holds an empty id: it takes the ids of artifacts, with a comma between two")
	}
	if len(named) > artifacts.IDsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ids", len(named), artifacts.IDsMax)
	}
	ids := make([]string, 0, len(named))
	for _, name := range named {
		id, err := core.ParseArtifactID(name)
		if err != nil {
			return nil, core.InputErrorf("ids", apicode.InvalidInput, "ids holds %q, which is no artifact id: it takes the ids of artifacts, with a comma and no space between two", name)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
