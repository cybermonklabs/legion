package gcp

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"

	"github.com/sjawhar/envoy/infra/core"
)

// DispatchSigningKeyArgs are one entry of signingKeys: a generation that the component generates,
// or the name and key of an existing Kubernetes Secret in the component's namespace.
type DispatchSigningKeyArgs struct {
	Generation *int   `pulumi:"generation,optional"`
	SecretName string `pulumi:"secretName,optional"`
	SecretKey  string `pulumi:"secretKey,optional"`
}

// Annotate names the type gcp:DispatchSigningKey in the schema, for the reason NATSUserArgs's
// gives.
func (s *DispatchSigningKeyArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchSigningKey") }

type dispatchSecretKey struct{ name, key string }

func (k dispatchSecretKey) set() bool { return k != dispatchSecretKey{} }

func refuseDispatchSecretKey(nameInput, keyInput string, named dispatchSecretKey) error {
	const together = "%s required when %s is set: %s and %s are set together or not at all"
	switch {
	case !named.set():
		return nil
	case named.name == "":
		return dispatchSecretKeyError(nameInput, together, nameInput, keyInput, nameInput, keyInput)
	case named.key == "":
		return dispatchSecretKeyError(keyInput, together, keyInput, nameInput, nameInput, keyInput)
	case !dnsSubdomain(named.name):
		return dispatchSecretKeyError(nameInput, "%s %q must be a DNS subdomain", nameInput, named.name)
	case !isSecretKey(named.key):
		return dispatchSecretKeyError(keyInput, "%s %q must match %s", keyInput, named.key, secretKeyRule)
	}
	return nil
}

func refuseDispatchOwnSecret(nameInput string, named, own dispatchSecretKey) error {
	if named.name != own.name {
		return nil
	}
	return dispatchSecretKeyError(nameInput, "%s %q is the Secret that the component writes, and a value named here leaves it: name a Secret of your own", nameInput, named.name)
}

func dispatchSecretKeyError(input, format string, args ...any) error {
	list, _, _ := strings.Cut(input, "[")
	return core.InputErrorf(list, format, args...)
}

func (s dispatchSettings) dispatchSecretName() string { return s.hostname + "-dispatch" }

func (s *dispatchSettings) setDispatchSecretKeys(args *DispatchArgs) error {
	own := func(key string) dispatchSecretKey { return dispatchSecretKey{s.dispatchSecretName(), key} }
	var err error
	if s.signingKeyGenerations, s.signingKeys, err = newDispatchSigningKeys(args, own("DISPATCH_SIGNING_KEY")); err != nil {
		return err
	}
	s.sharedAgentToken = args.SharedAgentToken == nil || *args.SharedAgentToken
	for _, value := range []struct {
		named               *dispatchSecretKey
		nameInput, keyInput string
		given, own          dispatchSecretKey
	}{
		{&s.pushKey, "pushKeySecretName", "pushKeySecretKey",
			dispatchSecretKey{args.PushKeySecretName, args.PushKeySecretKey}, own("DISPATCH_PUSH_VAPID_KEY")},
		{&s.signInClientSecret, "signInClientSecretName", "signInClientSecretKey",
			dispatchSecretKey{args.SignInClientSecretName, args.SignInClientSecretKey}, own("DISPATCH_SIGNIN_CLIENT_SECRET")},
	} {
		if err := refuseDispatchSecretKey(value.nameInput, value.keyInput, value.given); err != nil {
			return err
		}
		if err := refuseDispatchOwnSecret(value.nameInput, value.given, value.own); err != nil {
			return err
		}
		*value.named = value.given
		if !value.given.set() {
			*value.named = value.own
		}
	}
	s.generatedPushKey = args.PushKeySecretName == ""
	if args.GeneratedPushKey != nil {
		if s.generatedPushKey && !*args.GeneratedPushKey {
			return core.InputErrorf("generatedPushKey", "generatedPushKey is false without pushKeySecretName, which leaves Dispatch no Web Push key: name one, or unset generatedPushKey")
		}
		s.generatedPushKey = *args.GeneratedPushKey
	}
	s.listenerSharedToken = args.ListenerSharedToken == nil || *args.ListenerSharedToken
	return nil
}

func newDispatchSigningKeys(args *DispatchArgs, own dispatchSecretKey) ([]int, []dispatchSecretKey, error) {
	if len(args.SigningKeys) == 0 {
		generations, err := newDispatchSigningKeyGenerations(args)
		return generations, []dispatchSecretKey{own}, err
	}
	var generations []int
	keys := make([]dispatchSecretKey, len(args.SigningKeys))
	for i, entry := range args.SigningKeys {
		named := dispatchSecretKey{entry.SecretName, entry.SecretKey}
		nameInput := fmt.Sprintf("signingKeys[%d].secretName", i)
		switch {
		case entry.Generation == nil && !named.set():
			return nil, nil, core.InputErrorf("signingKeys", "signingKeys[%d] names no key: give a generation, or secretName and secretKey", i)
		case entry.Generation == nil:
			if err := refuseDispatchSecretKey(nameInput, fmt.Sprintf("signingKeys[%d].secretKey", i), named); err != nil {
				return nil, nil, err
			}
			if err := refuseDispatchOwnSecret(nameInput, named, own); err != nil {
				return nil, nil, err
			}
			keys[i] = named
		case named.set():
			return nil, nil, core.InputErrorf("signingKeys", "signingKeys[%d] gives a generation and a Secret, and an entry is one key: make them two entries", i)
		case *entry.Generation < 0:
			return nil, nil, core.InputErrorf("signingKeys", "signingKeys[%d] is generation %d, which names no resource: a generation is 0, the key a running deployment already holds, or a number above it", i, *entry.Generation)
		case len(generations) > 0:
			return nil, nil, core.InputErrorf("signingKeys", "signingKeys[%d] is a second generation: the Secret %s holds the generated keys as one value, so the list holds one generation at most", i, own.name)
		default:
			generations, keys[i] = append(generations, *entry.Generation), own
		}
		if slices.Contains(keys[:i], keys[i]) {
			return nil, nil, core.InputErrorf("signingKeys", "signingKeys[%d] repeats the Secret %s's key %s; the server refuses a repeated DISPATCH_SIGNING_KEY entry at boot", i, keys[i].name, keys[i].key)
		}
	}
	if len(args.SigningKeyGenerations) == 0 {
		return generations, keys, nil
	}
	if len(generations) > 0 {
		return nil, nil, core.InputErrorf("signingKeys", "signingKeys has a generation beside signingKeyGenerations: beside signingKeys, signingKeyGenerations only keeps the keys that no pod reads any more, so give the generation in one of them")
	}
	kept, err := newDispatchSigningKeyGenerations(args)
	return kept, keys, err
}

func secretListEnv(name string, values []dispatchSecretKey) corev1.EnvVarArray {
	if len(values) == 1 {
		return corev1.EnvVarArray{secretEnv(name, values[0].name, values[0].key)}
	}
	env := make(corev1.EnvVarArray, 0, len(values)+1)
	references := make([]string, len(values))
	for i, value := range values {
		// envoy-dispatch config check refuses a DISPATCH_ name that is no setting.
		part := strings.TrimPrefix(name, "DISPATCH_") + "_" + strconv.Itoa(i+1)
		env = append(env, secretEnv(part, value.name, value.key))
		references[i] = "$(" + part + ")"
	}
	return append(env, valueEnv(name, strings.Join(references, " ")))
}
