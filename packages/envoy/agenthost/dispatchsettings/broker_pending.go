package dispatchsettings

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type pendingSource struct{ named string }

func (p pendingSource) read(context.Context) (subjectToken, error) {
	return subjectToken{}, errors.New(p.named + " is not ported yet")
}

func (p pendingSource) describe() string { return p.named }

func metadataIdentity(audience string, env Env) subjectSource {
	return pendingSource{named: "this machine's Google identity token"}
}

func poolIdentity(subject subjectSource, audience, serviceAccount, tokenAudience string, env Env, held *hookkit.Held) subjectSource {
	return pendingSource{named: "the pool identity"}
}

func githubActionsIdentity(requestURL, requestToken, audience string, held *hookkit.Held) subjectSource {
	return pendingSource{named: "the GitHub Actions identity"}
}

func enrolledBoxKey(ctx context.Context, env Env) (*dpopKey, error) { return nil, nil }

type signInRecord struct {
	person       string
	issuer       string
	clientID     string
	refreshToken string
	boxKey       string
	thumbprint   string
	enrollmentID string
	signedInAt   string
}

type signInFlow struct {
	issuer       string
	clientID     string
	clientSecret string
}

func personTradeOff(env Env) (bool, error) {
	switch env.trimmed("PERSON_SIGNIN_TRADE") {
	case "":
		return false, nil
	case "off":
		return true, nil
	}
	return false, newSettingError("PERSON_SIGNIN_TRADE holds a value other than off: it takes off or nothing; set it to off where this process's own credentials trade this machine and never a person signed in on it, and leave it unset where they trade the person signed in here")
}

func chooseSignIn(env Env) (*signInRecord, error) {
	if off, err := personTradeOff(env); off || err != nil {
		return nil, err
	}
	return nil, nil
}

func signInFlowOf(env Env) (*signInFlow, error) { return nil, nil }

func settingsFilePath(env Env) string { return "" }

func unrenewable(record *signInRecord, flow *signInFlow) bool {
	return flow == nil || (record.clientID != "" && record.clientID != flow.clientID)
}

func enrollmentEnded(ctx context.Context, brokerURL string, record *signInRecord, held *hookkit.Held) (bool, error) {
	return true, nil
}

func personIdentity(record *signInRecord, flow *signInFlow, held *hookkit.Held) (personSource, error) {
	return nil, errors.New("the person sign-in is not ported yet")
}

func signInSessionName(person, thumbprint string) string {
	name := "signin-" + person
	if thumbprint == "" {
		return name
	}
	return name + "-" + string([]rune(thumbprint)[:min(12, len([]rune(thumbprint)))])
}

func newNoSignInClientError(readHome bool) error {
	return &settingError{message: "a person is signed in on this machine", name: "NoSignInClientError"}
}
