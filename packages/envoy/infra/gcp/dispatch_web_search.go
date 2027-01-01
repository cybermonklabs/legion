package gcp

import "github.com/cybermonklabs/legion/packages/envoy/infra/core"

const (
	dispatchWebSearchKeyVolume = "web-search-key"
	dispatchWebSearchKeyDir    = "/var/run/secrets/web-search"
	dispatchWebSearchKeyFile   = "key"
)

type dispatchWebSearch struct {
	kind string
	key  bool
}

func newDispatchWebSearch(args *DispatchArgs) (dispatchWebSearch, error) {
	if args.WebSearchKind == nil {
		return dispatchWebSearch{}, refuseDispatchInputsWithout("webSearchKind", "it names the search service that the other web search inputs configure", []dispatchInput{
			{"webSearchEndpoint", args.WebSearchEndpoint != nil},
			{"webSearchKeySecret", args.WebSearchKeySecret != nil},
		})
	}
	if *args.WebSearchKind == "" {
		return dispatchWebSearch{}, core.InputErrorf("webSearchKind", "webSearchKind is empty; leave it unset for a Dispatch with no web search")
	}
	return dispatchWebSearch{kind: *args.WebSearchKind, key: args.WebSearchKeySecret != nil}, nil
}
