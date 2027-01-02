package going

import (
	"maps"
	"net/http"
	"regexp"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/goingrun"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/contracts/keyshape"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

var projectKeyInText = regexp.MustCompile(keyshape.ProjectKeyShape)

func goingSources(request agentwire.CallRequest, asked string, answer agentwire.CallAnswer, refusal *apirefusal.AgentRefusal) goingrun.Sources {
	noted := sourcesShownIn(answer.Body)
	noted.Named = append(noted.Named, projectsNamedIn([]byte(asked))...)
	if refusal != nil {
		noted.Named = append(noted.Named, projectsNamedIn([]byte(refusal.Message))...)
	}
	change := request.Kind == agentwire.KindPlan || request.Row != nil
	noted.Every = noted.Every || request.Tool == agentwire.ReadRoster || request.Tool == "dispatch_priorities" ||
		change && (refusal != nil || answer.Status >= http.StatusBadRequest)
	return noted
}

func sourcesShownIn(body []byte) goingrun.Sources {
	agents, err := contracts.FindDispatchAgents(body)
	return goingrun.Sources{Named: projectsNamedIn(body), Every: err != nil || len(agents.Placed()) != 0}
}

func projectsNamedIn(texts ...[]byte) []string {
	named := make(map[string]struct{})
	for _, text := range texts {
		for _, key := range projectKeyInText.FindAll(text, -1) {
			named[string(key)] = struct{}{}
		}
	}
	return slices.Collect(maps.Keys(named))
}
