package dispatchsettings

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	signInDirVar              = "AGENT_SECRETS_SIGNIN_DIR"
	personVar                 = "AGENT_SECRETS_PERSON"
	signInIssuerVar           = "AGENT_SECRETS_SIGNIN_ISSUER"
	signInClientIDVar         = "AGENT_SECRETS_SIGNIN_CLIENT_ID"
	signInClientSecretFileVar = "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"
	defaultSignInIssuer       = "https://accounts.google.com"
	signInsDir                = "signins"
)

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

func signInDirectory(env Env) string {
	if named := env.get(signInDirVar); named != "" {
		return named
	}
	base := env.get("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(env.get("HOME"), ".local", "state")
	}
	return filepath.Join(base, "agent-secrets", signInsDir)
}

func bunReadError(err error, path string) error {
	var pathErr *fs.PathError
	var errno syscall.Errno
	if errors.As(err, &pathErr) && errors.As(err, &errno) {
		if pathErr.Op == "read" {
			return hookkit.NodeError(errno, "read", "", "")
		}
		return hookkit.NodeError(errno, "open", path, "")
	}
	return err
}

func readSignIn(path string) (*signInRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &namedError{message: "read the sign-in at " + path + ": " + bunReadError(err, path).Error(), name: "Error", cause: err}
	}
	value, err := hookkit.DecodeJS([]byte(decodeUTF8(raw)))
	if err != nil {
		return nil, errors.New("read the sign-in at " + path + ": it is not JSON; run: " + signInCommand)
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, errors.New("read the sign-in at " + path + ": it holds no JSON object; run: " + signInCommand)
	}
	members := []string{"person", "issuer", "client_id", "refresh_token", "box_key", "thumbprint", "enrollment_id", "signed_in_at"}
	read := make([]string, len(members))
	for i, member := range members {
		given, _ := object.Get(member)
		if given == nil {
			given = ""
		}
		text, isText := given.(string)
		if !isText {
			return nil, errors.New("read the sign-in at " + path + ": its " + member + " is not a string; run: " + signInCommand)
		}
		read[i] = text
	}
	record := &signInRecord{person: read[0], issuer: read[1], clientID: read[2], refreshToken: read[3], boxKey: read[4], thumbprint: read[5], enrollmentID: read[6], signedInAt: read[7]}
	if record.person == "" || record.refreshToken == "" || record.boxKey == "" {
		return nil, errors.New("the sign-in at " + path + " names no person, no refresh token or no box key; run: " + signInCommand)
	}
	return record, nil
}

func compareUTF16(a, b string) int {
	left, right := hookkit.UTF16(a), hookkit.UTF16(b)
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] != right[i] {
			if left[i] < right[i] {
				return -1
			}
			return 1
		}
	}
	return len(left) - len(right)
}

func listSignIns(dir string) ([]*signInRecord, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && errno == syscall.ENOENT {
			return nil, nil
		}
		cause := err
		if errors.As(err, &errno) {
			cause = hookkit.NodeError(errno, "scandir", dir, "")
		}
		return nil, &namedError{message: "read this machine's sign-ins: " + cause.Error(), name: "Error", cause: cause}
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return compareUTF16(names[i], names[j]) < 0 })
	records := make([]*signInRecord, 0, len(names))
	for _, name := range names {
		record, err := readSignIn(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	sort.SliceStable(records, func(i, j int) bool { return compareUTF16(records[i].person, records[j].person) < 0 })
	return records, nil
}

func namesOf(records []*signInRecord) string {
	names := make([]string, len(records))
	for i, record := range records {
		names[i] = personNamed(record.person)
	}
	return strings.Join(names, ", ")
}

func chooseSignIn(env Env) (*signInRecord, error) {
	if off, err := personTradeOff(env); off || err != nil {
		return nil, err
	}
	records, err := listSignIns(signInDirectory(env))
	if err != nil {
		return nil, err
	}
	person := strings.ToLower(env.trimmed(personVar))
	if len(records) == 0 {
		return nil, nil
	}
	if person != "" {
		for _, record := range records {
			if strings.ToLower(record.person) == person {
				return record, nil
			}
		}
		return nil, newSettingError(personVar + " names someone who is not signed in on this machine; set it to one of the people signed in here (" + namesOf(records) + "), or sign that person in with: " + signInCommand)
	}
	if len(records) == 1 {
		return records[0], nil
	}
	return nil, newSettingError(strconv.Itoa(len(records)) + " people are signed in on this machine (" + namesOf(records) + "), so this session must say which one it acts for: set " + personVar + " to one of them")
}

func signInSessionName(person, thumbprint string) string {
	name := "signin-" + person
	if thumbprint == "" {
		return name
	}
	units := hookkit.UTF16(thumbprint)
	return name + "-" + hookkit.FromUTF16(units[:min(12, len(units))])
}

func newNoSignInClientError(readHome bool) error {
	where := "this process's environment names no sign-in client to renew that sign-in with, and names no HOME to read the settings file under"
	if readHome {
		where = "neither this process's environment nor " + settingsFileShown + " names a sign-in client to renew that sign-in with"
	}
	return &settingError{message: "a person is signed in on this machine, and " + where + ": set " + signInClientIDVar + " and " + signInClientSecretFileVar + " in one of them", name: "NoSignInClientError"}
}

func signInClientError(message string) error {
	return &settingError{message: message, name: "SignInClientError"}
}

func signInFlowOf(env Env) (*signInFlow, error) {
	clientID := env.trimmed(signInClientIDVar)
	secretFile := env.trimmed(signInClientSecretFileVar)
	issuer := env.trimmed(signInIssuerVar)
	if clientID == "" && secretFile == "" {
		file, err := readSettingsFile(env)
		if err != nil {
			return nil, err
		}
		clientID, secretFile = file[signInClientIDVar], file[signInClientSecretFileVar]
		if issuer == "" {
			issuer = file[signInIssuerVar]
		}
	}
	if clientID == "" && secretFile == "" {
		return nil, nil
	}
	if clientID == "" || secretFile == "" {
		return nil, signInClientError("a person's sign-in needs both " + signInClientIDVar + " and " + signInClientSecretFileVar + "; this machine has one of them")
	}
	secret, err := os.ReadFile(secretFile)
	if err != nil {
		return nil, signInClientError("read the sign-in client's secret: " + signInClientSecretFileVar + " names a file that could not be read (" + readErrorCode(err) + ")")
	}
	if issuer != "" {
		if _, ok := hookkit.HTTPURL(issuer); !ok {
			return nil, signInClientError(signInIssuerVar + " is not an http or https URL")
		}
	}
	if issuer == "" {
		issuer = defaultSignInIssuer
	}
	return &signInFlow{issuer: hookkit.WithoutTrailingSlashes(issuer), clientID: clientID, clientSecret: hookkit.TrimJS(decodeUTF8(secret))}, nil
}

func unrenewable(record *signInRecord, flow *signInFlow) bool {
	return flow == nil || (record.clientID != "" && record.clientID != flow.clientID)
}
