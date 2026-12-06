package raw

import (
	"errors"
	"slices"
	"strings"
)

const RawDiscoveryFile = RawCapacityDir + "/discovery.json"

// DiscoveryScope is written only by a collection that names its census repository
// (RawManifest.CensusRepository), and holds that one repository. Its absence beside that
// name leaves discovery incomplete; with no census repository there is no discovery at all.
type DiscoveryScope struct {
	Repositories []string           `json:"repositories"`
	Reasons      []DiscoveryProblem `json:"reasons"`
}

type DiscoveryProblem struct {
	Code       string `json:"code"`
	Repository string `json:"repository"`
	Source     string `json:"source"`
}

func ParseDiscoveryScope(body []byte) (DiscoveryScope, error) {
	var scope DiscoveryScope
	if err := decodeStrict(body, &scope); err != nil {
		return DiscoveryScope{}, err
	}
	if scope.Repositories == nil || scope.Reasons == nil || !slices.IsSorted(scope.Repositories) {
		return DiscoveryScope{}, errors.New("discovery scope lacks its ordered repository list or reasons")
	}
	for i, repo := range scope.Repositories {
		if !IsRepositoryName(repo) || i > 0 && scope.Repositories[i-1] == repo {
			return DiscoveryScope{}, errors.New("discovery scope has an invalid or duplicate repository")
		}
	}
	for _, reason := range scope.Reasons {
		if reason.Code == "" || reason.Source == "" || reason.Repository != "" && !IsRepositoryName(reason.Repository) {
			return DiscoveryScope{}, errors.New("discovery scope has an invalid reason")
		}
	}
	return scope, nil
}

// IsDiscoveryFile separates census completeness from unrelated baseline-window
// inputs. A discovery failure is retained as a blocking header reason, not hidden.
func IsDiscoveryFile(name string) bool {
	if name == RawDiscoveryFile {
		return true
	}
	parts := strings.Split(name, "/")
	return len(parts) == 3 && parts[0] == RawCapacityDir && parts[2] == "inventory.jsonl"
}

func discoveryRepository(name string) string {
	parts := strings.Split(name, "/")
	if len(parts) != 3 {
		return ""
	}
	repo, _ := unsplitRepo(parts[1])
	return repo
}

func (d *rawDirData) discoveryFailure(name, code string) {
	d.discoveryPresent = true
	d.discoveryProblems = append(d.discoveryProblems, DiscoveryProblem{Code: code, Repository: discoveryRepository(name), Source: name})
	if name == RawDiscoveryFile {
		d.discoveryScope = nil
	} else if r := d.capacity[discoveryRepository(name)]; r != nil {
		// readFile may have parsed a prefix before a checksum or syntax failure.
		// Those pages are not trusted discovery evidence.
		r.Inventory = nil
	}
}
