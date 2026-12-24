package buckets

import "github.com/sjawhar/envoy/infra/core"

// HubUserName names the static user `envoy-infra buckets create` connects as on a hub of the
// one-machine setup or the AWS components, whose topology grant does not reach the copied buckets.
const HubUserName = "buckets"

// HubUser is the static hub user nkey's seed signs in as, with exactly Grant() as its rules. Like
// every keyed user it is one of the callout's auth_users, so the auth service never judges it, and
// so the grant is all it holds.
func HubUser(nkey string) core.User {
	publish, subscribe := Grant()
	return core.User{
		Name:      HubUserName,
		NKey:      nkey,
		Publish:   &core.Rules{Allow: publish},
		Subscribe: &core.Rules{Allow: subscribe},
	}
}
