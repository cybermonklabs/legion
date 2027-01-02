package dispatchsettings

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type codexBroker struct {
	Thread    string
	Overrides map[string]*string
}

const (
	paneSettingsRefusal = "the Codex pane requires its own thread, generation and absolute broker receipt path"
	paneReceiptNotReady = "the Codex pane's broker receipt is not ready"
	paneReceiptMismatch = "the broker receipt belongs to a different Codex thread or launch generation"
	podThreadRefusal    = "the Codex role requires its native thread UUID and the bridge marker for this launch"
	podIdentityRefusal  = "the Codex role requires a kubernetes or oidc machine identity with its token file and key directory, and Dispatch broker settings"
	podMarkerMismatch   = "the bridge marker names a different Codex thread"
	podReceiptMismatch  = "the role receipt names a different Codex thread"
	podBindingInvalid   = "the Codex bridge marker or role receipt is missing or invalid"
)

var zodUUID = regexp.MustCompile(`^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)

var errBindingInvalid = errors.New(podBindingInvalid)

func brokerOnly() map[string]*string {
	on, off := "1", "off"
	return map[string]*string{
		"CIPHER_TOKEN_FILE":             nil,
		"DISPATCH_BROKER_DPOP_KEY_FILE": nil,
		"DISPATCH_BROKER_TOKEN_FILE":    nil,
		"DISPATCH_TOKEN_BROKER":         &on,
		"PERSON_SIGNIN_TRADE":           &off,
	}
}

func codexRoleBroker(env Env, session string) (codexBroker, string) {
	if pane, ok := env.lookup("LEGION_CODEX_PANE_RECEIPT"); ok {
		return codexPaneBroker(pane, env, session)
	}
	marker, ok := env.lookup("LEGION_CODEX_THREAD_FILE")
	if !ok {
		return codexBroker{}, ""
	}
	return codexPodBroker(marker, env, session)
}

func launchGeneration(env Env) (int64, bool) {
	value, ok := env.lookup("LEGION_GENERATION")
	if !ok {
		return 0, false
	}
	generation := jsNumber(value)
	if !isSafeInteger(generation) || generation < 1 {
		return 0, false
	}
	return int64(generation), true
}

func codexPaneBroker(path string, env Env, session string) (codexBroker, string) {
	session = hookkit.TrimJS(session)
	generation, ok := launchGeneration(env)
	if !filepath.IsAbs(path) || session == "" || !ok {
		return codexBroker{}, paneSettingsRefusal
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return codexBroker{}, paneReceiptNotReady
	}
	binding, ok := paneReceipt(decodeUTF8(raw))
	if !ok {
		return codexBroker{}, paneReceiptNotReady
	}
	if binding.session != session || binding.generation != float64(generation) {
		return codexBroker{}, paneReceiptMismatch
	}
	overrides := brokerOnly()
	pane := "pane"
	overrides["AGENT_SECRETS_MACHINE_IDENTITY"] = &pane
	overrides["AGENT_SECRETS_PANE_REGISTRAR"] = &binding.registrar
	return codexBroker{Thread: binding.session, Overrides: overrides}, ""
}

type paneBinding struct {
	session    string
	generation float64
	registrar  string
}

func zodObjectOf(text string) (hookkit.Object, bool) {
	if !jsonValid(text) {
		return nil, false
	}
	value, err := decodeJSONValue(text)
	if err != nil {
		return nil, false
	}
	object, ok := value.(hookkit.Object)
	return object, ok
}

func zodString(object hookkit.Object, key string) (string, bool) {
	value, _ := object.Get(key)
	text, ok := value.(string)
	return text, ok
}

func zodUUIDField(object hookkit.Object, key string) (string, bool) {
	text, ok := zodString(object, key)
	return text, ok && zodUUID.MatchString(text)
}

func zodNonBlank(object hookkit.Object, key string) (string, bool) {
	text, ok := zodString(object, key)
	text = hookkit.TrimJS(text)
	return text, ok && text != ""
}

func paneReceipt(text string) (paneBinding, bool) {
	object, ok := zodObjectOf(text)
	if !ok {
		return paneBinding{}, false
	}
	session, sessionOK := zodUUIDField(object, "session")
	raw, _ := object.Get("generation")
	number, isNumber := raw.(json.Number)
	generation := jsNumber(number.String())
	generationOK := isNumber && isSafeInteger(generation) && generation > 0
	registrar, registrarOK := zodNonBlank(object, "registrar")
	if !sessionOK || !generationOK || !registrarOK {
		return paneBinding{}, false
	}
	return paneBinding{session: session, generation: generation, registrar: registrar}, true
}

func codexPodBroker(marker string, env Env, session string) (codexBroker, string) {
	thread := hookkit.TrimJS(session)
	home := env.get("CODEX_HOME")
	generation, ok := launchGeneration(env)
	if !zodUUID.MatchString(thread) || !ok || !filepath.IsAbs(home) || marker != filepath.Join(home, "thread-"+strconv.FormatInt(generation, 10)+".json") {
		return codexBroker{}, podThreadRefusal
	}
	broker, _ := env.lookup("DISPATCH_TOKEN_BROKER")
	identity, _ := env.lookup("AGENT_SECRETS_MACHINE_IDENTITY")
	if broker != "1" || (identity != "kubernetes" && identity != "oidc") || env.trimmed("AGENT_SECRETS_URL") == "" || !filepath.IsAbs(env.get("AGENT_SECRETS_MACHINE_TOKEN_FILE")) || !filepath.IsAbs(env.get("AGENT_SECRETS_KEY_DIR")) {
		return codexBroker{}, podIdentityRefusal
	}
	started, err := readPrivateBinding(marker)
	if err != nil {
		return codexBroker{}, podBindingInvalid
	}
	startedThread, threadOK := zodUUIDField(started, "threadId")
	transcript, transcriptOK := zodString(started, "transcriptPath")
	if !threadOK || !transcriptOK || !filepath.IsAbs(transcript) {
		return codexBroker{}, podBindingInvalid
	}
	if startedThread != thread {
		return codexBroker{}, podMarkerMismatch
	}
	bound, err := readPrivateBinding(marker + ".role")
	if err != nil {
		return codexBroker{}, podBindingInvalid
	}
	boundThread, threadOK := zodUUIDField(bound, "threadId")
	if _, claimOK := zodNonBlank(bound, "claimToken"); !threadOK || !claimOK {
		return codexBroker{}, podBindingInvalid
	}
	if boundThread != thread {
		return codexBroker{}, podReceiptMismatch
	}
	return codexBroker{Thread: thread, Overrides: brokerOnly()}, ""
}

func readPrivateBinding(path string) (hookkit.Object, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var info syscall.Stat_t
	if err := syscall.Fstat(fd, &info); err != nil {
		return nil, err
	}
	if info.Mode&syscall.S_IFMT != syscall.S_IFREG || info.Mode&0o777 != 0o600 || int(info.Uid) != os.Getuid() {
		return nil, errBindingInvalid
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	text := decodeUTF8(raw)
	if !jsonValid(text) {
		return nil, errBindingInvalid
	}
	value, err := decodeJSONValue(text)
	if err != nil {
		return nil, err
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, errBindingInvalid
	}
	return object, nil
}
