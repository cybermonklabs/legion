package gcp

import (
	"cmp"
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

func newDispatchNamedSecret(nameInput, keyInput string, named, own dispatchSecretKey) (dispatchSecretKey, error) {
	if err := refuseDispatchSecretKey(nameInput, keyInput, named); err != nil {
		return dispatchSecretKey{}, err
	}
	if named.name == own.name {
		return dispatchSecretKey{}, dispatchSecretKeyError(nameInput, "%s %q is the Secret that the component writes, and a value named here leaves it: name a Secret of your own", nameInput, named.name)
	}
	return cmp.Or(named, own), nil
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
	if s.pushKey, err = newDispatchNamedSecret("pushKeySecretName", "pushKeySecretKey",
		dispatchSecretKey{args.PushKeySecretName, args.PushKeySecretKey}, own("DISPATCH_PUSH_VAPID_KEY")); err != nil {
		return err
	}
	if s.signInClientSecret, err = newDispatchNamedSecret("signInClientSecretName", "signInClientSecretKey",
		dispatchSecretKey{args.SignInClientSecretName, args.SignInClientSecretKey}, own("DISPATCH_SIGNIN_CLIENT_SECRET")); err != nil {
		return err
	}
	s.generatedPushKey = args.PushKeySecretName == "" || args.KeepGeneratedPushKey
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
		switch {
		case entry.Generation == nil && !named.set():
			return nil, nil, core.InputErrorf("signingKeys", "signingKeys[%d] names no key: give a generation, or secretName and secretKey", i)
		case entry.Generation == nil:
			var err error
			if keys[i], err = newDispatchNamedSecret(fmt.Sprintf("signingKeys[%d].secretName", i), fmt.Sprintf("signingKeys[%d].secretKey", i), named, own); err != nil {
				return nil, nil, err
			}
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
		return nil, nil, core.InputErrorf("signingKeyGenerations", "signingKeyGenerations is set while signingKeys names a generation: first check that both name the same generation, then unset signingKeyGenerations and leave signingKeys as it is. Set it again only in the later update that takes the generation out of signingKeys, where it keeps that key for one more update")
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
		part := strings.TrimPrefix(name, "DISPATCH_") + "_" + strconv.Itoa(i+1)
		env = append(env, secretEnv(part, value.name, value.key))
		references[i] = "$(" + part + ")"
	}
	return append(env, valueEnv(name, strings.Join(references, " ")))
}
