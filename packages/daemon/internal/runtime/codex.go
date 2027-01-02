package runtime

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	CodexHomeVariable      = "CODEX_HOME"
	CodexURLVariable       = "LEGION_CODEX_BASE_URL"
	CodexModelVariable     = "LEGION_CODEX_MODEL"
	CodexTokenFileVariable = "LEGION_CODEX_TOKEN_FILE"
	CodexPodTokenFile      = "/var/run/operator/token"
)

func ReplacedByCodex(name string) bool {
	return name == CodexHomeVariable || name == "AGENT_SESSION_OMP_ID"
}

// CodexModel is a model of the gateway, and how much it thinks, which is empty for the model's own choice.
type CodexModel struct {
	ID, Effort string
}

var codexModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func ResolveCodexModel(base, selector string) (CodexModel, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "#") || strings.ContainsFunc(base, unicode.IsSpace) {
		return CodexModel{}, fmt.Errorf("%s must name an absolute HTTP or HTTPS Responses gateway base URL without credentials, query or fragment", CodexURLVariable)
	}
	model, effort, hasEffort := strings.Cut(strings.TrimPrefix(selector, "openai/"), ":")
	if !codexModelID.MatchString(model) {
		return CodexModel{}, fmt.Errorf("%s must name a bare Responses model or a model prefixed by openai/", CodexModelVariable)
	}
	if hasEffort {
		switch effort {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent":
		default:
			return CodexModel{}, fmt.Errorf("%s has an unsupported Codex reasoning effort", CodexModelVariable)
		}
	}
	return CodexModel{ID: model, Effort: effort}, nil
}

var codexID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func CodexHome(root string, spec SpawnSpec) (string, error) {
	if !filepath.IsAbs(root) || spec.Generation == 0 {
		return "", errors.New("Codex needs an absolute claim home root and a launch generation")
	}
	if spec.CodexFreshGeneration > spec.Generation {
		return "", errors.New("the Codex claim's fresh session generation is newer than its launch generation")
	}
	if spec.ResumeSession != "" || spec.ResumeByAgent {
		return "", errors.New("Codex resumes only from its recorded thread ID and transcript together")
	}
	file, id := spec.ResumeSessionFile, spec.ResumeSessionID
	if file == "" && id == "" {
		generation := spec.CodexHomeGeneration
		if generation == 0 {
			generation = spec.Generation
		}
		if generation < spec.CodexFreshGeneration || generation > spec.Generation {
			return "", errors.New("the recorded Codex home is outside the authorized fresh session's generations")
		}
		return filepath.Join(root, strconv.FormatUint(generation, 10)), nil
	}
	if !codexID.MatchString(id) || file == "" {
		return "", errors.New("Codex resumes only from its recorded native thread ID and transcript together")
	}
	rel, err := filepath.Rel(root, file)
	if err != nil || !filepath.IsLocal(rel) || file != filepath.Clean(file) {
		return "", errors.New("the recorded transcript is outside the claim's Codex home")
	}
	generation, subpath, ok := strings.Cut(rel, string(filepath.Separator))
	parsed, parseErr := strconv.ParseUint(generation, 10, 64)
	if !ok || parseErr != nil || parsed == 0 || parsed > spec.Generation || strconv.FormatUint(parsed, 10) != generation ||
		!strings.HasPrefix(subpath, "sessions/") || !strings.HasPrefix(filepath.Base(subpath), "rollout-") ||
		!strings.HasSuffix(subpath, "-"+id+".jsonl") {
		return "", errors.New("the recorded transcript is not a native rollout for that thread in the claim's Codex home")
	}
	return filepath.Join(root, generation), nil
}

type CodexInstall struct {
	Binary string
}
