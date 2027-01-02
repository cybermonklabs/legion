package brokersettings

import (
	"slices"

	"github.com/sjawhar/envoy/infra/core"
)

// ProcessLockSetting names the local directory the broker uses to prove that an earlier process exited.
const ProcessLockSetting = "BROKER_PROCESS_LOCK_DIR"

// ProcessLockDir is mounted on a writable volume that survives container restarts.
const ProcessLockDir = "/run/broker-process"

// SignInSwitchSetting turns off sign-in for the serving generation while the candidate stages it.
const SignInSwitchSetting = "BROKER_SIGNIN"

// SignInClientSecretFilename is the mounted candidate OAuth client credential.
const SignInClientSecretFilename = "client-secret"

// PolicyActivationRole names a mounted input of a staged generation.
type PolicyActivationRole string

const (
	ActivationProfiles           PolicyActivationRole = "candidateProfiles"
	ActivationSettings           PolicyActivationRole = "candidateSettings"
	ActivationRequest            PolicyActivationRole = "request"
	ActivationSignIn             PolicyActivationRole = "candidateSignIn.secretVersion"
	ActivationAirlockCertificate PolicyActivationRole = "candidateAirlockCa.certificateSecretVersion"
	ActivationAirlockKey         PolicyActivationRole = "candidateAirlockCa.keySecretVersion"
)

// PolicyActivationInputs holds the native pinned references for each role, regardless of cloud.
type PolicyActivationInputs[Ref any] struct {
	Profiles, Settings, Request            *Ref
	SignIn, AirlockCertificate, AirlockKey *Ref
}

// PolicyActivationFile describes where the broker reads a pinned generation input.
type PolicyActivationFile[Ref any] struct {
	Role              PolicyActivationRole
	Setting, Filename string
	Ref               *Ref
}

// Files returns the mounted policy files. The transports supply native references and keep any deployed path aliases.
func (a PolicyActivationInputs[Ref]) Files() []PolicyActivationFile[Ref] {
	files := []PolicyActivationFile[Ref]{
		{ActivationProfiles, "BROKER_CANDIDATE_PROFILES_FILE", "candidate-profiles.json", a.Profiles},
		{ActivationSettings, "BROKER_CANDIDATE_POLICY_SETTINGS_FILE", "candidate-policy-settings.json", a.Settings},
		{ActivationRequest, "BROKER_POLICY_ACTIVATION_FILE", "policy-activation.json", a.Request},
		{ActivationSignIn, "BROKER_SIGNIN_CLIENT_SECRET_FILE", SignInClientSecretFilename, a.SignIn},
		{ActivationAirlockCertificate, "BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE", "candidate-airlock.crt", a.AirlockCertificate},
		{ActivationAirlockKey, "BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE", "candidate-airlock.key", a.AirlockKey},
	}
	return slices.DeleteFunc(files, func(file PolicyActivationFile[Ref]) bool { return file.Ref == nil })
}

// Check validates which roles can be used beside the serving generation.
func (a PolicyActivationInputs[Ref]) Check(activeSignIn, activeAirlock bool, settingsInput string) error {
	if a.SignIn != nil && (activeSignIn || a.Settings == nil) {
		const field = "policyActivation.candidateSignIn"
		return core.InputErrorf(field, "%s requires policyActivation.%s and an active policy with sign-in off", field, settingsInput)
	}
	if (a.AirlockCertificate != nil || a.AirlockKey != nil) && !activeAirlock {
		const field = "policyActivation.candidateAirlockCa"
		return core.InputErrorf(field, "%s requires airlock", field)
	}
	return nil
}
