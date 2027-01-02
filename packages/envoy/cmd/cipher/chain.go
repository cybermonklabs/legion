package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
)

var errSourceAbsent = errors.New("this source has nothing for the caller")

type sourceAbsent struct {
	reason string
	told   bool
}

func (e *sourceAbsent) Error() string        { return e.reason }
func (e *sourceAbsent) Is(target error) bool { return target == errSourceAbsent }

func absent(format string, args ...any) error {
	return &sourceAbsent{reason: fmt.Sprintf(format, args...)}
}

func passedOver(format string, args ...any) error {
	return &sourceAbsent{reason: fmt.Sprintf(format, args...), told: true}
}

type sourceDescription struct {
	detail   string
	revision string
	signIn   *cipherclient.SignInBinding
}

type signerSource struct {
	name     string
	build    func(ctx context.Context) (enrollmentID string, signer Signer, err error)
	describe func(ctx context.Context) (sourceDescription, error)
	held     func() (proofSigner, error)
}

func signerChain(base cipheraddr.Address, dir string, passOver bool, stderr io.Writer, revision string) []signerSource {
	return []signerSource{keyDirSource(dir), signInSource(base, passOver, stderr, revision), helperSource(revision), machineChainSource(revision)}
}

func selectSigner(dir string, stderr io.Writer, passOver bool) (string, Signer, error) {
	if err := migrateKeyDirMachineSession(dir); err != nil {
		return "", nil, err
	}
	type built struct {
		id     string
		signer Signer
	}
	_, got, err := walkChain(signerChain(brokerBaseURL(), dir, passOver, stderr, ""), stderr, func(source signerSource) (built, error) {
		id, signer, err := source.build(context.Background())
		return built{id, signer}, err
	})
	return got.id, got.signer, err
}

func describeSource(base cipheraddr.Address, dir string, stderr io.Writer) (string, sourceDescription, error) {
	if err := migrateKeyDirMachineSession(dir); err != nil {
		return "", sourceDescription{}, err
	}
	return walkChain(signerChain(base, dir, true, stderr, ""), stderr, func(source signerSource) (sourceDescription, error) {
		return source.describe(context.Background())
	})
}

func heldSigner() (proofSigner, error) {
	name, signer, err := walkChain(signerChain(brokerBaseURL(), keyDir(), true, nil, ""), nil, func(source signerSource) (proofSigner, error) {
		return source.held()
	})
	if err != nil && !errors.Is(err, errNoBrokerIdentity) {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return signer, err
}

func walkChain[T any](chain []signerSource, stderr io.Writer, pick func(signerSource) (T, error)) (string, T, error) {
	var none T
	reasons := make([]string, 0, len(chain))
	var told []string
	tell := func(after string) {
		if stderr == nil {
			return
		}
		for _, reason := range told {
			fmt.Fprintf(stderr, "agent-secrets: %s; %s\n", reason, after)
		}
	}
	for _, source := range chain {
		got, err := pick(source)
		var why *sourceAbsent
		switch {
		case err == nil:
			tell("using the " + source.name + " source")
			return source.name, got, nil
		case errors.As(err, &why) && why.told:
			told = append(told, why.reason)
			reasons = append(reasons, source.name+": "+err.Error())
		case errors.Is(err, errSourceAbsent):
			reasons = append(reasons, source.name+": "+err.Error())
		default:
			tell("tried the " + source.name + " source next")
			return source.name, none, err
		}
	}
	return "", none, fmt.Errorf("%w: %s", errNoBrokerIdentity, strings.Join(reasons, "; "))
}

var errNoBrokerIdentity = errors.New("no broker identity for this process")

func keyDirSource(dir string) signerSource {
	build := func(context.Context) (string, Signer, error) {
		keyPath := filepath.Join(dir, keyFile)
		if !exists(keyPath) {
			if freshMarker(clock.Real(), dir) {
				return "", nil, fmt.Errorf("%s holds %s and no key.pem yet: the launcher that wrote it is still enrolling this process", keyDirName(), pendingMarker)
			}
			why, err := unfinishedEnrollment(dir)
			if err != nil {
				return "", nil, err
			}
			if why != "" {
				return "", nil, fmt.Errorf("%s holds no key.pem, and its launcher's enrollment did not finish (%s): this process acts as no other identity until the launcher enrolls it", keyDirName(), why)
			}
			return "", nil, absent("no key.pem in %s (a launcher puts one there for a box or a pod)", keyDirName())
		}
		key, err := loadKey(keyPath, keyDirFile(keyFile))
		if err != nil {
			return "", nil, err
		}
		id, err := readEnrollment(filepath.Join(dir, enrollmentFile), keyDirFile("the enrollment file"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && strings.TrimSpace(clientGetenv(cipherclient.IdentityVar)) == cipherclient.IdentityPane {
				return "", nil, absent("the pane's key is for its session")
			}
			if reason, rerr := readTrimmed(filepath.Join(dir, enrollmentErrorFile)); rerr == nil {
				return "", nil, fmt.Errorf("%w (%s: %s)", err, enrollmentErrorFile, reason)
			}
			return "", nil, err
		}
		return id, &fileSigner{key: key, enrollmentID: id}, nil
	}
	return signerSource{name: "key-dir", build: build, describe: func(ctx context.Context) (sourceDescription, error) {
		_, signer, err := build(ctx)
		if err != nil {
			return sourceDescription{}, err
		}
		revision, err := fileSignerRevision(dir, signer)
		return sourceDescription{detail: keyDirName(), revision: revision}, err
	}, held: func() (proofSigner, error) {
		_, signer, err := build(context.Background())
		return signer, err
	}}
}

func fileSignerRevision(dir string, signer Signer) (string, error) {
	loaded, ok := signer.(*fileSigner)
	if !ok {
		return "", errors.New("the selected source did not provide a file signer")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("locate the selected signer's directory: %w", redact.File(err))
	}
	target, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("resolve the selected signer's directory: %w", redact.File(err))
	}
	thumbprint, err := proof.Thumbprint(&loaded.key.PublicKey)
	if err != nil {
		return "", fmt.Errorf("identify the selected signer's key: %w", err)
	}
	return identityDigest(fmt.Sprintf("%q:%q:%q:%q", absolute, target, thumbprint, loaded.enrollmentID)), nil
}

func unfinishedEnrollment(dir string) (string, error) {
	if os.Getenv("AGENT_SECRETS_KEY_DIR") == "" {
		return "", nil
	}
	for _, file := range []struct{ name, why string }{
		{pendingMarker, "a stale " + pendingMarker},
		{enrollmentErrorFile, enrollmentErrorFile},
		{enrollmentFile, "an " + enrollmentFile + " with no key.pem"},
		{lostKeyMarker, "an " + lostKeyMarker + " with no key.pem"},
		{keyFile, "a " + keyFile + " that cannot be read"},
	} {
		_, err := os.Lstat(filepath.Join(dir, file.name))
		switch {
		case err == nil:
			return file.why, nil
		case !errors.Is(err, os.ErrNotExist):
			return "", fmt.Errorf("look for a launcher's files in %s: %w", keyDirName(), redact.File(err))
		}
	}
	return "", nil
}
func readEnrollment(path, file string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", file, redact.File(err))
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return id, nil
}

var errSignInSelectionChanged = errors.New("the selected sign-in changed")

func signInSource(base cipheraddr.Address, passOver bool, stderr io.Writer, revision string) signerSource {
	store := cipherclient.SignIns(homeGetenv)
	var keep func(keptSignIn)
	if passOver {
		keep = func(renewal keptSignIn) {
			if err := keepSignIn(renewal); err != nil && stderr != nil {
				fmt.Fprintf(stderr, "agent-secrets: %s\n", notKept(renewal.person, err))
			}
		}
	}
	find := func(ctx context.Context) (cipherclient.SignInRecord, *ecdsa.PrivateKey, error) {
		record, err := store.Choose(os.Getenv(cipherclient.PersonVar))
		if errors.Is(err, cipherclient.ErrNoSignIn) {
			return cipherclient.SignInRecord{}, nil, absent("nobody has signed in on this machine with `%s` (%s holds no sign-in)", cipherclient.SignInCommand, cipherclient.SignInStoreName)
		}
		if err != nil {
			return cipherclient.SignInRecord{}, nil, err
		}
		if revision != "" && record.Binding().Revision != revision {
			return cipherclient.SignInRecord{}, nil, errSignInSelectionChanged
		}
		key, err := record.Key()
		if err != nil {
			return cipherclient.SignInRecord{}, nil, err
		}
		if !passOver {
			return record, key, nil
		}
		return record, key, signInPassedOver(ctx, base, record, key)
	}
	build := func(ctx context.Context) (string, Signer, error) {
		record, key, err := find(ctx)
		if err != nil {
			return "", nil, err
		}
		signer, err := signInSigner(base, store, record, key, keep, revision != "")
		if err != nil {
			return "", nil, err
		}
		return signer.enrollmentID, signer, nil
	}

	return signerSource{
		name:  "sign-in",
		build: build,
		describe: func(ctx context.Context) (sourceDescription, error) {
			record, _, err := find(ctx)
			if err != nil {
				return sourceDescription{}, err
			}
			binding := record.Binding()
			return sourceDescription{detail: record.Person, signIn: &binding}, nil
		},
		held: func() (proofSigner, error) {
			_, signer, err := build(context.Background())
			return signer, err
		},
	}
}

func signInPassedOver(ctx context.Context, base cipheraddr.Address, record cipherclient.SignInRecord, key *ecdsa.PrivateKey) error {
	_, renewal := signInRenewal(record)
	var unrenewable *unrenewableSignIn
	if !errors.As(renewal, &unrenewable) {
		return nil
	}
	if record.EnrollmentID != "" {
		if base.Empty() {
			return nil
		}
		_, _, err := newClient(base).proofCall(ctx, &fileSigner{key: key, enrollmentID: record.EnrollmentID}, http.MethodGet, "/v1/enrollments/self", nil)
		if err != nil && !enrollmentNotLive(err) {
			return fmt.Errorf("ask the broker %s names whether %s's sign-in holds a live enrollment, since this machine cannot renew it (GET /v1/enrollments/self): %w",
				brokerURLVar, record.Person, err)
		}
		if err == nil {
			return nil
		}
	}
	return passedOver("%s's sign-in holds no live enrollment, and this machine cannot renew it: %s", record.Person, unrenewable.why)
}

func helperSource(revision string) signerSource {
	find := func() (helperAnswer, error) {
		answer := probeHelper(clock.Real())
		switch {
		case !answer.there:
			if _, named := helperSocket(); named {
				return answer, helperFailure(answer.sock, errors.New("the socket AGENT_SECRETS_HELPER_SOCK names is absent, so the helper is stopped; start it, or unset AGENT_SECRETS_HELPER_SOCK for a process in none of its sessions"), false)
			}
			if helperInstalled() {
				return answer, helperFailure(answer.sock, fmt.Errorf("the socket is absent and the helper is installed (%s), so the helper is stopped; start it: systemctl --user start %s", helper.UnitPath(homeGetenv), helper.UnitName), false)
			}
			return answer, absent("the helper socket %s is absent and no helper is installed here (AGENT_SECRETS_HELPER_SOCK; `agent-secrets register` starts a session the helper signs for)", answer.sock)
		case answer.err != nil:
			return answer, helperFailure(answer.sock, answer.err, false)
		case answer.resp.OK, answer.resp.Code == helper.CodeNotEnrolled:
			return answer, nil
		case answer.resp.Code == helper.CodeNotASession:
			return answer, absent("this process is in no session the helper at %s registered", answer.sock)
		default:
			return answer, helperFailure(answer.sock, helperRefusal(answer.resp), true)
		}
	}
	build := func(context.Context) (string, Signer, error) {
		answer, err := find()
		if err != nil {
			return "", nil, err
		}
		signer := &helperSigner{sock: answer.sock}
		if revision != "" {
			actual, err := answer.revision()
			if err != nil {
				return "", nil, err
			}
			if revision != actual {
				return "", nil, errHelperSelectionChanged
			}
			signer.binding = answer.resp.SignerBinding
		}
		return "", signer, nil
	}

	return signerSource{
		name:  "helper",
		build: build,
		describe: func(context.Context) (sourceDescription, error) {
			answer, err := find()
			if err != nil {
				return sourceDescription{}, err
			}
			revision, err := answer.revision()
			return sourceDescription{detail: answer.sock, revision: revision}, err
		},
		held: func() (proofSigner, error) {
			_, signer, err := build(context.Background())
			return signer, err
		},
	}
}

var errMachineSelectionChanged = errors.New("the selected machine enrollment changed before the broker request")

func machineChainSource(revision string) signerSource {
	return signerSource{
		name: "machine",
		build: func(ctx context.Context) (string, Signer, error) {
			signer, err := readMachineCache()
			if err != nil {
				return "", nil, err
			}
			if revision != "" {
				if signer == nil {
					return "", nil, errMachineSelectionChanged
				}
				actual, err := fileSignerRevision(machineCacheDir(), signer)
				if err != nil {
					return "", nil, err
				}
				if revision != actual {
					return "", nil, errMachineSelectionChanged
				}
				signer.register = func(context.Context, string) (*ecdsa.PrivateKey, string, error) {
					return nil, "", errors.New("the selected machine enrollment is no longer live, run `agent-secrets self` before retrying")
				}
			} else if signer == nil {
				signer, err = registerMachine(ctx, "")
			}
			if err != nil {
				return "", nil, err
			}
			return signer.enrollmentID, signer, nil
		},
		describe: func(ctx context.Context) (sourceDescription, error) {
			cached, err := readMachineCache()
			if err != nil {
				return sourceDescription{}, err
			}
			if cached != nil {
				revision, err := fileSignerRevision(machineCacheDir(), cached)
				return sourceDescription{detail: "the cached enrollment in " + machineCacheName, revision: revision}, err
			}
			identity, skipped, err := machineSource(ctx, false)
			if err != nil {
				return sourceDescription{}, err
			}
			if identity == nil {
				return sourceDescription{}, absent("%s", joinSkipped(skipped))
			}
			return sourceDescription{detail: identity.Describe()}, nil
		},
		held: func() (proofSigner, error) {
			signer, err := readMachineCacheNow()
			if err != nil {
				return nil, err
			}
			return signer, nil
		},
	}
}

var noLauncherCredential = map[string]string{
	cipherclient.IdentityKubernetes:    "the broker mints no launcher credential for a Kubernetes identity, so no session could be registered under it",
	cipherclient.IdentityOIDC:          "the broker mints no launcher credential for an OIDC token, so no session could be registered under it",
	cipherclient.IdentityGitHubActions: "the broker mints no launcher credential for a GitHub Actions run, so no session could be registered under it",
	cipherclient.IdentityPane:          "a pane's key is a session key that its launcher enrolled, and the broker mints no launcher credential for it",
	cipherclient.IdentityDeviceLogin:   "a device login is the launcher credential that dispatch login --device keeps in its own file, and agent-secrets trades only an identity the broker mints its own launcher credential for",
}

func machineSource(ctx context.Context, keep bool) (cipherclient.Source, []cipherclient.Skipped, error) {
	return machineSourceAt(ctx, brokerBaseURL(), keep)
}

func machineSourceAt(ctx context.Context, base cipheraddr.Address, keep bool) (cipherclient.Source, []cipherclient.Skipped, error) {
	if kind := strings.TrimSpace(clientGetenv(cipherclient.IdentityVar)); kind != "" {
		if why, refused := noLauncherCredential[kind]; refused {
			return nil, nil, &settingError{fmt.Errorf("%s=%s is not one agent-secrets takes: %s; set %s or %s, or unset it to find this machine's identity from the broker's settings",
				cipherclient.IdentityVar, kind, why, cipherclient.IdentityMetadata, cipherclient.IdentityPool)}
		}
		identity, err := cipherclient.OwnKeyIdentity(clientGetenv, "agent-secrets")
		return identity, nil, err
	}
	if base.Empty() {
		return nil, []cipherclient.Skipped{{Source: "broker settings", Reason: brokerURLVar + " names no broker to read the exchange audience from"}}, nil
	}
	if err := requireTrustedBrokerURL(base); err != nil {
		return nil, nil, &settingError{err}
	}
	settings, err := newClient(base).Settings(ctx)
	var refused *apiError
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		settings, err = Settings{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the broker's exchange audience (GET /v1/settings) to find this machine's identity: %w", err)
	}
	if settings.GoogleExchangeAudience == "" {
		return nil, []cipherclient.Skipped{{Source: "broker settings", Reason: fmt.Sprintf(
			"the broker at %s names no exchange audience in GET /v1/settings (a broker from before it published one, or one that accepts no machine identity)",
			base)}}, nil
	}
	if err := checkGoogleAudience(base, settings.GoogleExchangeAudience); err != nil {
		return nil, nil, err
	}
	identity, skipped, err := cipherclient.DetectMachineIdentity(ctx, settings.GoogleExchangeAudience, os.Getenv)
	if err != nil || identity == nil || !keep {
		return identity, skipped, err
	}
	if err := keepGoogleAudience(base, settings.GoogleExchangeAudience); err != nil {
		return nil, nil, err
	}
	return identity, skipped, nil
}

func joinSkipped(skipped []cipherclient.Skipped) string {
	reasons := make([]string, len(skipped))
	for i, s := range skipped {
		reasons[i] = s.Reason
	}
	return strings.Join(reasons, "; ")
}
