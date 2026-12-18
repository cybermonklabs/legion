package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestAzureLoginReleasesNoProjectedTokenWithoutAConfiguredSecret(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "azure-token")
	const token = "ey" + "JhbGciOiJSUzI1NiJ9.ey" + "JleHAiOjQxMDI0NDQ4MDB9.c2lnbmF0dXJl"
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	stored := policytest.TypeSecret("AZURE_LOGIN", fixtureOperator, policy.TierHuman, policy.TypeAzureLogin, `{"tenant_id":"tenant","client_id":"client"}`)
	local := memory.New(stored)
	set, err := policytest.Loader(local).Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	machine := &Machine{
		Policy:  policytest.Current(t, local),
		Secrets: local,
		Minters: map[string]Minter{policy.TypeAzureLogin: (secrets.AzureLogin{TokenFile: file}).Mint},
	}
	secret := set.Secrets["AZURE_LOGIN"]
	value, _, _, err := machine.release(t.Context(), requestedSecret{name: secret.Name, source: secret.Source, decision: policy.Approval}, secret, nil, false, secrets.AzureAuthHumanTier)
	if value.Value != "" || !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "refused" {
		t.Fatalf("release returned class %s, value present %t; want refused mint and no token", secrets.MintErrorClass(err), value.Value != "")
	}
}

func TestAzureLoginReleaseUsesThePolicySecretNameAndTier(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "azure-token")
	const token = "ey" + "JhbGciOiJSUzI1NiJ9.ey" + "JleHAiOjQxMDI0NDQ4MDB9.c2lnbmF0dXJl"
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, secret, tier, owner, decision string
		retagServiceGrant, allowed          bool
	}{
		{"another human secret", "OTHER_LOGIN", policy.TierHuman, policy.OwnerShared, policy.Approval, false, false},
		{"shared agent secret", "OTHER_LOGIN", policy.TierAgent, policy.OwnerShared, policy.Automatic, false, false},
		{"configured agent secret", "AZURE_LOGIN", policy.TierAgent, otherPerson, policy.Approval, false, false},
		{"automatic service grant after retag", "AZURE_LOGIN", policy.TierHuman, policy.OwnerShared, policy.Automatic, true, false},
		{"configured human secret", "AZURE_LOGIN", policy.TierHuman, policy.OwnerShared, policy.Approval, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored := policytest.TypeSecret(row.secret, row.owner, row.tier, policy.TypeAzureLogin,
				`{"tenant_id":"tenant","client_id":"client","name":"AZURE_LOGIN","human_tier":true}`)
			if row.retagServiceGrant {
				stored.Tags[policy.TagOwner] = fixtureService
				stored.Tags[policy.TagTier] = policy.TierAgent
			}
			local := memory.New(stored)
			set, err := policytest.Loader(local, fixtureService).Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			secret, ok := set.Secrets[row.secret]
			if !ok {
				t.Fatal("policy did not serve the Azure login fixture")
			}
			decision, err := set.Evaluate(row.secret, policy.Requester{Operator: fixtureOperator, Service: fixtureService})
			if err != nil || decision.Outcome != row.decision {
				t.Fatalf("policy decision = %+v, %v, want %s", decision, err, row.decision)
			}
			granted := requestedSecret{name: secret.Name, source: secret.Source, decision: decision.Outcome}
			if row.retagServiceGrant {
				stored.Tags[policy.TagOwner] = row.owner
				stored.Tags[policy.TagTier] = row.tier
				local.Put(stored)
				current, err := policytest.Loader(local, fixtureService).Load(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				secret, ok = current.Secrets[row.secret]
				if !ok || secret.Tier != policy.TierHuman {
					t.Fatal("policy did not serve the retagged secret as human tier")
				}
			}
			machine := &Machine{
				Policy:  policytest.Current(t, local, fixtureService),
				Secrets: local,
				Minters: map[string]Minter{policy.TypeAzureLogin: (secrets.AzureLogin{TokenFile: file, SecretName: "AZURE_LOGIN"}).Mint},
				// As main wires it, beside the minter's SecretName.
				AzureLoginSecret: "AZURE_LOGIN",
			}
			auth := secrets.AzureAuthNone
			if secret.Tier == policy.TierHuman && granted.decision == policy.Approval {
				auth = secrets.AzureAuthHumanTier
			}
			value, _, _, err := machine.release(t.Context(), granted, secret, nil, false, auth)
			if row.allowed {
				var got map[string]string
				if err != nil || json.Unmarshal([]byte(value.Value), &got) != nil || got["federated_token"] != token {
					t.Fatal("release of the configured human-tier secret did not return its token")
				}
			} else if value.Value != "" || !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "refused" {
				t.Fatalf("release returned class %s, value present %t; want refused mint and no token", secrets.MintErrorClass(err), value.Value != "")
			}
		})
	}
}

// TestOnlyTheConfiguredAzureSecretNeedsAPersonsApproval: the azure-login secret
// BROKER_AZURE_LOGIN_SECRET names (Machine.AzureLoginSecret) releases the broker's own projected
// token, so a release of it on an automatic grant is refused before its minter is asked anything,
// and a person's approval releases it. Every other azure-login secret mints a token of its own
// ServiceAccount and releases at the tier its owner chose: an agent-tier secret of the requester's
// own releases on the policy's automatic grant, and its minter is asked for that stored secret.
func TestOnlyTheConfiguredAzureSecretNeedsAPersonsApproval(t *testing.T) {
	t.Parallel()
	const minted = "stand-in-azure-document"
	// operator asks for and owns every row's secret. Its email's local part is the namespace of
	// azure.example.probe, so the policy serves that dotted name as its own rather than refusing
	// it (policy.ReasonNamespaceOwnerMismatch).
	const operator = "example@example.com"
	for _, row := range []struct {
		name, secret, tier, decision string
		released                     bool
	}{
		{"another secret on an automatic grant", "azure.example.probe", policy.TierAgent, policy.Automatic, true},
		{"the configured secret on an automatic grant", "AZURE_ADMIN", policy.TierAgent, policy.Automatic, false},
		{"the configured secret on a person's approval", "AZURE_ADMIN", policy.TierHuman, policy.Approval, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			local := memory.New(policytest.TypeSecret(row.secret, operator, row.tier, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)))
			set, err := policytest.Loader(local).Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			secret, ok := set.Secrets[row.secret]
			if !ok {
				t.Fatalf("policy did not serve the Azure login fixture %s", row.secret)
			}
			decision, err := set.Evaluate(row.secret, policy.Requester{Operator: operator})
			if err != nil || decision.Outcome != row.decision {
				t.Fatalf("policy decision for %s = %+v, %v; want %s", row.secret, decision, err, row.decision)
			}
			var asked []secrets.MintRequest
			machine := &Machine{
				Policy:  policytest.Current(t, local),
				Secrets: local,
				Minters: map[string]Minter{policy.TypeAzureLogin: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					asked = append(asked, req)
					return secrets.Minted{Value: minted}, nil
				}},
				AzureLoginSecret: "AZURE_ADMIN",
			}
			auth := secrets.AzureAuthNone
			if row.tier == policy.TierHuman && decision.Outcome == policy.Approval {
				auth = secrets.AzureAuthHumanTier
			}
			value, _, _, err := machine.release(t.Context(), requestedSecret{name: secret.Name, source: secret.Source, decision: decision.Outcome}, secret, nil, false, auth)
			if row.released {
				if err != nil || value.Value != minted {
					t.Fatalf("release of %s on decision %s = value %q, %v; want the minter's value", row.secret, row.decision, value.Value, err)
				}
				if len(asked) != 1 || asked[0].Source != row.secret {
					t.Fatalf("release of %s asked the minter %+v; want one request of source %s", row.secret, asked, row.secret)
				}
				return
			}
			if value.Value != "" || !errors.Is(err, ErrMintFailed) || secrets.MintErrorClass(err) != "refused" || !strings.Contains(err.Error(), "Azure login requires verified approval") {
				t.Fatalf("release of %s on decision %s = class %s, %v, value present %t; want a refused mint that says it needs a verified approval", row.secret, row.decision, secrets.MintErrorClass(err), err, value.Value != "")
			}
			if len(asked) != 0 {
				t.Fatalf("release of %s on decision %s asked the minter %d times; want none", row.secret, row.decision, len(asked))
			}
		})
	}
}

// TestAnAzureLoginSplitCarriesTheApplicationAndTenantItsDocumentNames: the proxy holds every
// exchange of an azure-login's federated token to the application and tenant the name's own
// document names, so the split the proxy is answered from carries those two beside the token's
// slot - read out of what the real minter writes, so the ids are the stored document's and not
// a shape this test made up - while the session's document keeps both in the clear, as az
// needs them. A value of another kind carries none.
func TestAnAzureLoginSplitCarriesTheApplicationAndTenantItsDocumentNames(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "azure-token")
	const token = "ey" + "JhbGciOiJSUzI1NiJ9.ey" + "JleHAiOjQxMDI0NDQ4MDB9.c2lnbmF0dXJl"
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	minted, err := (secrets.AzureLogin{TokenFile: file, SecretName: "AZURE_LOGIN"}).Mint(t.Context(), secrets.MintRequest{
		Name: "AZURE_LOGIN", Source: "AZURE_LOGIN", AzureAuth: secrets.AzureAuthHumanTier, Value: `{"tenant_id":"the-tenant","client_id":"the-application"}`,
	})
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	split, err := airlockSplitOf(proxyrules.WayExchange, policy.TypeAzureLogin, "", minted.Value)
	if err != nil {
		t.Fatalf("airlockSplitOf: %v", err)
	}
	if want := (secrets.AzureLoginValue{TenantID: "the-tenant", ClientID: "the-application"}); split.azure != want {
		t.Fatalf("the split carries %+v; want the document's %+v", split.azure, want)
	}
	if !maps.Equal(split.values, map[string]string{SlotAzureFederated: token}) {
		t.Fatalf("the split's slots are %v; want the federated token's alone, holding the minted token", split.slots())
	}
	shape, err := split.fill(map[string]string{SlotAzureFederated: "the-placeholder"})
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	var released map[string]string
	if err := json.Unmarshal([]byte(shape), &released); err != nil {
		t.Fatalf("the released login is no JSON object: %v", err)
	}
	if released["tenant_id"] != "the-tenant" || released["client_id"] != "the-application" || released["federated_token"] != "the-placeholder" {
		t.Errorf("the session's login holds tenant_id %q, client_id %q and the placeholder %t; want both ids as minted and the placeholder in the token's place",
			released["tenant_id"], released["client_id"], released["federated_token"] == "the-placeholder")
	}

	for _, other := range []struct {
		name  string
		way   string
		kind  string
		value string
	}{
		{"a stored value", proxyrules.WaySwap, "", "a-stored-value"},
		{"a stored AWS key pair", proxyrules.WaySign, "", `{"access_key_id":"AKIAEXAMPLE","secret_access_key":"not-a-secret"}`},
	} {
		split, err := airlockSplitOf(other.way, other.kind, "", other.value)
		if err != nil || split.azure != (secrets.AzureLoginValue{}) {
			t.Errorf("%s split as %+v, %v; want no application or tenant", other.name, split.azure, err)
		}
	}
}

// TestAnAzureLoginThatNamesNoApplicationOrTenantIsReleasedNowhere: the proxy could hold an
// exchange to no empty id, so a document whose tenant or application is missing, empty or no
// string is a shape refusal, released neither to the session nor to the proxy. The refusal
// names the field and carries nothing the document holds.
func TestAnAzureLoginThatNamesNoApplicationOrTenantIsReleasedNowhere(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value, field string }{
		{"no tenant_id", `{"client_id":"the-application","federated_token":"the-federated-token"}`, "tenant_id"},
		{"an empty tenant_id", `{"tenant_id":"","client_id":"the-application","federated_token":"the-federated-token"}`, "tenant_id"},
		{"a tenant_id that is no string", `{"tenant_id":7,"client_id":"the-application","federated_token":"the-federated-token"}`, "tenant_id"},
		{"no client_id", `{"tenant_id":"the-tenant","federated_token":"the-federated-token"}`, "client_id"},
		{"an empty client_id", `{"tenant_id":"the-tenant","client_id":"","federated_token":"the-federated-token"}`, "client_id"},
		{"a client_id that is no string", `{"tenant_id":"the-tenant","client_id":["the-application"],"federated_token":"the-federated-token"}`, "client_id"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := airlockSplitOf(proxyrules.WayExchange, policy.TypeAzureLogin, "", row.value)
			if !errors.Is(err, ErrAirlockValueShape) {
				t.Fatalf("airlockSplitOf = %v; want ErrAirlockValueShape", err)
			}
			words := err.Error()
			if !strings.Contains(words, row.field) {
				t.Errorf("the refusal %q does not name %s", words, row.field)
			}
			for _, held := range []string{"the-tenant", "the-application", "the-federated-token"} {
				if strings.Contains(words, held) {
					t.Errorf("the refusal %q carries %q, which the document holds", words, held)
				}
			}
		})
	}
}

func TestAzureLoginMintAuthDerivation(t *testing.T) {
	t.Parallel()
	azure, err := record.ParseTarget([]string{azureRGA})
	if err != nil {
		t.Fatal(err)
	}
	other, err := record.ParseTarget([]string{googlePA})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, tier, decider, way   string
		target                     record.Target
		narrowed, admin, automatic bool
		want                       secrets.AzureAuth
	}{
		{name: "human approved", tier: policy.TierHuman, decider: fixtureOperator, want: secrets.AzureAuthHumanTier},
		{name: "judge signed group", tier: policy.TierJudge, decider: record.JudgeActor(judgeModel), way: proxyrules.WayExchange, target: azure, want: secrets.AzureAuthScopedAirlock},
		{name: "owner signed group", tier: policy.TierJudge, decider: fixtureOperator, way: proxyrules.WayExchange, target: azure, want: secrets.AzureAuthScopedAirlock},
		{name: "owner with no target", tier: policy.TierJudge, decider: fixtureOperator, way: proxyrules.WayExchange, want: secrets.AzureAuthScopedAirlock},
		{name: "direct agent", tier: policy.TierAgent, decider: fixtureOperator, way: proxyrules.WayExchange, target: azure},
		{name: "unproxied judge", tier: policy.TierJudge, decider: fixtureOperator, target: azure},
		{name: "non-exchange judge", tier: policy.TierJudge, decider: fixtureOperator, way: proxyrules.WaySwap, target: azure},
		{name: "judge with no target", tier: policy.TierJudge, decider: record.JudgeActor(judgeModel), way: proxyrules.WayExchange},
		{name: "non-Azure target", tier: policy.TierJudge, decider: fixtureOperator, way: proxyrules.WayExchange, target: other},
		{name: "narrowed delivery", tier: policy.TierJudge, decider: fixtureOperator, way: proxyrules.WayExchange, target: azure, narrowed: true},
		{name: "administrator", tier: policy.TierJudge, decider: fixtureOperator, way: proxyrules.WayExchange, target: azure, admin: true},
		{name: "automatic decision", tier: policy.TierHuman, decider: fixtureOperator, automatic: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const name = "AZURE_LOGIN"
			set := policy.NewSet(map[string]policy.Secret{name: {Name: name, Source: policy.TypeSource(policy.TypeAzureLogin, "memory/source"), Tier: row.tier, MaxGrant: 15 * time.Minute, Admin: row.admin}})
			g := requestedSecret{name: name, decision: policy.Approval, target: row.target}
			if row.automatic {
				g.decision = policy.Automatic
			}
			var binding *proxyrules.Binding
			if row.way != "" {
				binding = &proxyrules.Binding{Way: row.way}
			}
			want := releaseRead{}
			if row.narrowed {
				want.narrowing = &GitHubAppNarrowing{}
			}
			got := (&Machine{}).azureMintAuth(grantRelease{set: set, decidedBy: row.decider}, g, binding, want)
			if got != row.want {
				t.Fatalf("azureMintAuth = %d; want %d", got, row.want)
			}
		})
	}
}

func signAzureReleaseRequest(t *testing.T, m *Machine, key *ecdsa.PrivateKey, name string, locations ...string) string {
	t.Helper()
	lifetime := 600
	signed, err := record.Sign(key, m.Audience, record.SecretDetails([]string{name}, locations), "ACME-1353: read the resource group", "", &lifetime, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestAzureLoginReleaseMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tier                                  string
		profile, judged, noTarget, refused, pending bool
	}{
		{name: "human source", tier: policy.TierHuman},
		{name: "human profile", tier: policy.TierAgent, profile: true},
		{name: "direct agent", tier: policy.TierAgent, refused: true},
		{name: "judge signed group", tier: policy.TierJudge, judged: true},
		{name: "owner signed group", tier: policy.TierJudge},
		{name: "owner with no target", tier: policy.TierJudge, noTarget: true},
		{name: "judge profile signed group", tier: policy.TierAgent, profile: true, judged: true},
		{name: "pending", tier: policy.TierJudge, pending: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
			const sourceName = "AZURE_SOURCE"
			name, owner := sourceName, fixtureOperator
			if row.refused {
				owner = otherPerson
			}
			source := policytest.TypeSecret(sourceName, owner, row.tier, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin))
			source.Tags[policy.TagProxy], source.Tags[policy.TagMaxGrant] = "azure", "15m"
			if row.tier == policy.TierJudge {
				source.Tags[policy.TagGuidance], source.Tags[policy.TagTarget] = "grant the resource read", record.TargetAzureResourceGroup
			}
			fixtureStore(m).Put(source)
			var profiles []string
			if row.profile {
				name = "AZURE_PROFILE"
				tier := policy.TierHuman
				if row.judged {
					tier = policy.TierJudge
				}
				profile := `{"name":"AZURE_PROFILE","source":"AZURE_SOURCE","tier":"` + tier + `"`
				if row.judged {
					profile += `,"guidance":"grant the resource read","target":"azure-resource-group"`
				}
				profiles = append(profiles, profile+`}`)
			}
			rollProfiles(t, m, policytest.KindsFileOf(`[{"name":"azure","hosts":["login.microsoftonline.com","management.azure.com"],"ways":["exchange"]}]`, profiles...))
			m.JudgeRemote = true
			file := filepath.Join(t.TempDir(), "azure-token")
			const token = "ey" + "JhbGciOiJSUzI1NiJ9.ey" + "JleHAiOjQxMDI0NDQ4MDB9.c2lnbmF0dXJl"
			if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			m.Minters = map[string]Minter{policy.TypeAzureLogin: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
				calls++
				return (secrets.AzureLogin{TokenFile: file, SecretName: sourceName}).Mint(ctx, req)
			}}
			var locations []string
			if !row.noTarget && (row.tier == policy.TierJudge || row.judged) {
				locations = []string{azureRGA}
			}
			req, err := m.Create(t.Context(), enr, signAzureReleaseRequest(t, m, key, name, locations...), "")
			if err != nil || req.RecordID == nil || req.State != "pending" {
				t.Fatalf("Create = %+v, %v", req, err)
			}
			if row.pending {
				if _, err := m.Values(t.Context(), req.ID, enr, ReleaseCall{}); err == nil {
					t.Fatal("pending request released")
				}
				if _, _, err := m.AirlockValues(t.Context(), req.ID); err == nil {
					t.Fatal("pending request released to airlock")
				}
				if calls != 0 {
					t.Fatal("pending request reached minter")
				}
				return
			}
			var decision Decision
			if row.judged {
				decision, err = m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
			} else {
				if req.JudgeDeciding {
					endHold(t, m, req.ID)
				}
				decision, err = m.ApplyDecision(t.Context(), *req.RecordID, true, owner)
			}
			if err != nil || decision.GrantID == "" {
				t.Fatalf("approve = %+v, %v", decision, err)
			}
			released, err := m.Values(t.Context(), decision.GrantID, enr, ReleaseCall{})
			if row.refused {
				if !errors.Is(err, ErrMintFailed) {
					t.Fatalf("agent release = %v; want mint refusal", err)
				}
				if _, _, err := m.AirlockValues(t.Context(), decision.GrantID); !errors.Is(err, ErrMintFailed) {
					t.Fatalf("agent airlock release = %v", err)
				}
				return
			}
			if err != nil || released.Airlock == nil {
				t.Fatalf("Values = %+v, %v", released, err)
			}
			var document map[string]string
			wireValue := released.Airlock.Names[name].Value
			if released.Values[name] != "" || json.Unmarshal([]byte(wireValue), &document) != nil || !strings.HasPrefix(document["federated_token"], placeholder.Prefix) || strings.Contains(wireValue, token) {
				t.Fatal("session release must hold a federation placeholder, not the projected token")
			}
			password := released.Airlock.Names[name].Slots[SlotAzureFederated]
			connection, err := m.AirlockConnection(t.Context(), password)
			if err != nil {
				t.Fatal(err)
			}
			others, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", []string{name})
			if err != nil || len(others) != 1 || !reflect.DeepEqual(others[0], connection) {
				t.Fatalf("enrollment projection = %+v, %v; connection %+v", others, err, connection)
			}
			values, _, err := m.AirlockValues(t.Context(), decision.GrantID)
			if err != nil || values[name].Slots[SlotAzureFederated] != token {
				t.Fatalf("AirlockValues = %+v, %v", values, err)
			}
			var want *proxyrules.Target
			if len(locations) > 0 {
				want = &proxyrules.Target{Kind: record.TargetAzureResourceGroup, Resources: []string{"00000000-0000-4000-8000-000000000001/rg-a"}}
			}
			if !reflect.DeepEqual(values[name].Target, want) {
				t.Fatalf("released target = %+v; want %+v", values[name].Target, want)
			}
			meta := connection.Names[name]
			if connection.Judged != row.judged {
				t.Fatalf("Judged = %t; want %t", connection.Judged, row.judged)
			}
			if want == nil {
				if meta.TargetKind != "" || len(meta.TargetResources) != 0 {
					t.Fatalf("fabricated target: %+v", meta)
				}
			} else if meta.TargetKind != want.Kind || !slices.Equal(meta.TargetResources, want.Resources) {
				t.Fatalf("connection target = %+v; want %+v", meta, want)
			}
			if !row.judged && readDecided(t, m, *req.RecordID).decidedBy != owner {
				t.Fatal("owner approval was relabeled as judged")
			}
			before := calls
			forged := storetest.ForgeRequestSignature(t, m.Store, *req.RecordID)
			if _, err := m.Store.Pool.Exec(t.Context(), `update requests set record_id=$2 where id=$1`, req.ID, forged); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Values(t.Context(), decision.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantChainInvalid) {
				t.Fatalf("invalid chain Values = %v", err)
			}
			if _, _, err := m.AirlockValues(t.Context(), decision.GrantID); err == nil {
				t.Fatal("invalid chain released to airlock")
			}
			if calls != before {
				t.Fatal("invalid chain reached Azure authorization/minter")
			}
		})
	}
}
