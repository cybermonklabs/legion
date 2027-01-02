package judge

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

const (
	judgeAccount    = "judge-model@example-project.iam.gserviceaccount.com"
	gatewayAudience = "https://gateway.example"
)

func tokenModel(model *modelStandIn, account *ciphertoken.GoogleAccount) Model {
	return NewModel(model.server.URL, testModel, string(agentloop.OpenAIChat), account)
}

func tokenData() Data {
	return Data{
		Keys:   []KeyData{{Name: testSecret}},
		Reason: pending().Reason,
		Issue:  &IssueData{Key: testIssue, Title: "The broker's model judge", Status: "doing"},
	}
}

func TestTheJudgePresentsTheMetadataIdentityTokenWithNoAccount(t *testing.T) {
	ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	model := newModel(t, verdictReply(Grant, "The reason names the issue."))
	account := ciphertoken.NewGoogleAccount(gatewayAudience)
	account.IAMCredentialsURL = iam.Server.URL

	verdict, _, _, err := tokenModel(model, account).Ask(t.Context(), tokenData())
	if err != nil || verdict.Word != Grant {
		t.Fatalf("Ask = %+v, %v; want the model's grant", verdict, err)
	}
	if got, want := model.presented(), "Bearer "+ciphertokentest.MetadataIdentityToken; len(got) != 1 || got[0] != want {
		t.Errorf("the model was presented %q; want one call with %q, the metadata server's identity token", got, want)
	}
	if got := iam.Requests(); len(got) != 0 {
		t.Errorf("IAM Service Account Credentials got %v; want no request from a judge with no account", got)
	}
}

func TestTheJudgePresentsTheMintedTokenWithAnAccount(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	model := newModel(t, verdictReply(Grant, "The reason names the issue."))
	account := ciphertoken.NewGoogleAccount(gatewayAudience)
	account.ServiceAccount = judgeAccount
	account.IAMCredentialsURL = iam.Server.URL

	verdict, _, _, err := tokenModel(model, account).Ask(t.Context(), tokenData())
	if err != nil || verdict.Word != Grant {
		t.Fatalf("Ask = %+v, %v; want the model's grant", verdict, err)
	}
	if got, want := model.presented(), "Bearer "+ciphertokentest.IAMIdentityToken; len(got) != 1 || got[0] != want {
		t.Errorf("the model was presented %q; want one call with %q, the minted token", got, want)
	}
	requests := iam.Requests()
	if len(requests) != 1 {
		t.Fatalf("IAM Service Account Credentials got %d requests; want the one mint", len(requests))
	}
	mint := requests[0]
	if want := "/v1/projects/-/serviceAccounts/" + judgeAccount + ":generateIdToken"; mint.Method != http.MethodPost || mint.Path != want {
		t.Errorf("the mint was %s %s; want POST %s", mint.Method, mint.Path, want)
	}
	if mint.Body["includeEmail"] != true || mint.Body["audience"] != gatewayAudience {
		t.Errorf("the mint asked %v; want includeEmail true and the audience %s", mint.Body, gatewayAudience)
	}
	if want := "Bearer " + ciphertokentest.MetadataAccessBearer; mint.Authorization != want {
		t.Errorf("the mint carried Authorization %q; want %q, the pod's own access token", mint.Authorization, want)
	}
	if got := metadata.Asked(ciphertokentest.MetadataIdentityPath); got != 0 {
		t.Errorf("the metadata server's identity path was asked %d times; want none with an account named", got)
	}
}

func TestTheJudgeHandsTheRequestOverWhenTheMintIsRefused(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	iam.AnswersStatus(http.StatusForbidden, `{"error":{"code":403,"message":"Permission 'iam.serviceAccounts.getOpenIdToken' denied on resource (or it may not exist).","status":"PERMISSION_DENIED"}}`)
	model := newModel(t, verdictReply(Grant, "The reason names the issue."))
	account := ciphertoken.NewGoogleAccount(gatewayAudience)
	account.ServiceAccount = judgeAccount
	account.IAMCredentialsURL = iam.Server.URL

	verdict, _, _, err := tokenModel(model, account).Ask(t.Context(), tokenData())
	if verdict.Word != Deny || err == nil {
		t.Fatalf("Ask = %+v, %v; want no verdict but an error", verdict, err)
	}
	for _, want := range []string{judgeAccount, gatewayAudience, "HTTP 403"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the mint's error %q does not name %q", err, want)
		}
	}
	if got := model.asked(); got != 0 {
		t.Errorf("the model got %d calls; want none without a token", got)
	}
	if got := metadata.Asked(ciphertokentest.MetadataIdentityPath); got != 0 {
		t.Errorf("the metadata server's identity path was asked %d times; a refused mint falls back to nothing", got)
	}
}
