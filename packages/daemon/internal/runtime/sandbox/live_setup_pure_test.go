// The Stage 4a setup checks' pure logic: the deployment setup argv and its non-secret marker.
// The live checks use these through the real Kubernetes launcher path; these tests keep parsing
// failures visible to ordinary go test without requiring a cluster.
package sandbox

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const liveSetupScript = `set -eu
cwd=$(pwd -P)
uid=$(id -u)
home=$(mktemp -d)
away=$(mktemp -d)
trap 'rm -rf -- "$home" "$away"' EXIT
away=$(cd "$away" && pwd -P)
ceiling=$(dirname -- "$away")
count=${GIT_CONFIG_COUNT:-0}
case $count in ''|*[!0-9]*) count=0 ;; esac
without_helper=
probe_git() {
  i=$count
  while [ "$i" -gt 0 ]; do
    i=$((i - 1))
    eval "key=\${GIT_CONFIG_KEY_$i-} value=\${GIT_CONFIG_VALUE_$i-}"
    if [ -n "$without_helper" ]; then
      case $(printf '%s' "$key" | LC_ALL=C tr '[:upper:]' '[:lower:]') in
        credential.*helper) value= ;;
      esac
    fi
    set -- "GIT_CONFIG_KEY_$i=$key" "GIT_CONFIG_VALUE_$i=$value" "$@"
  done
  env -i PATH="$PATH" LEGION_GH_OWNERS_DIR="${LEGION_GH_OWNERS_DIR-}" HOME="$home" \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 LC_ALL=C \
    GIT_CONFIG_COUNT="$count" "$@"
}
soh=$(printf '\001')
records=$(probe_git git config -z --show-scope --get-regexp '^credential\..*helper$' | tr '\n\0' '\001\n')
helper_scope=
helper=
helper_known=
helper_count=0
helper_effective=0
helper_lines=0
state=scope
while IFS= read -r line || [ -n "$line" ]; do
  if [ "$state" = scope ]; then
    scope=$line
    state=entry
    continue
  fi
  state=scope
  helper_lines=$((helper_lines + 1))
  novalue=
  case $line in
    *"$soh"*)
      key=${line%%"$soh"*}
      value=${line#*"$soh"}
      ;;
    *)
      key=$line
      value=
      novalue=1
      ;;
  esac
  known=
  case $key in
    credential.helper|credential.https://github.com.helper) [ -n "$novalue" ] || known=1 ;;
  esac
  if [ -n "$known" ] && [ -z "$value" ]; then
    helper_scope=
    helper=
    helper_known=
    helper_effective=0
    continue
  fi
  [ -z "$value" ] || helper_count=$((helper_count + 1))
  helper_effective=$((helper_effective + 1))
  helper_scope=$scope
  helper=$value
  helper_known=$known
done <<EOF
$records
EOF
helper_class=other
if [ "$helper_effective" -eq 1 ] && [ "$helper_scope" = command ] && [ -n "$helper_known" ] && [ "$helper" = '!legion git-credential' ]; then
  helper_class=expected
fi
if (cd "$away" && probe_git GIT_CEILING_DIRECTORIES="$ceiling" timeout 60 git ls-remote "$1" HEAD >/dev/null); then
  git=ok
else
  git=failed
fi
without_helper=1
status=0
control=$(cd "$away" && probe_git GIT_CEILING_DIRECTORIES="$ceiling" timeout 60 git ls-remote "$1" HEAD 2>&1 >/dev/null) || status=$?
` + liveSetupControlClass + `# Each path field is its length in bytes, a ':', and the path, so a path holding a space, or text
# that looks like a field, is read whole and no further (setupMarkerFields).
cwd_bytes=$(printf %s "$cwd" | wc -c | tr -d ' ')
away_bytes=$(printf %s "$away" | wc -c | tr -d ' ')
printf 'setup:%s:%s/%s cwd=%s:%s uid=%s ppid=%s git_from=%s:%s helper=%s helper_count=%s helper_effective=%s helper_lines=%s git=%s git_without_helper=%s git_without_helper_error=%s\n' "$LEGION_ROLE" "$POD_UID" "$LEGION_GENERATION" "$cwd_bytes" "$cwd" "$uid" "$PPID" "$away_bytes" "$away" "$helper_class" "$helper_count" "$helper_effective" "$helper_lines" "$git" "$git_without_helper" "$git_without_helper_error" >>"$LEGION_E2E_MARKER"
`

const liveSetupControlClass = `git_without_helper_error=
nl='
'
jwt_header() {
  jwt_b64=$(printf '%s' "$1" | LC_ALL=C tr '_-' '/+')
  case $((${#jwt_b64} % 4)) in
    1) jwt_b64=${jwt_b64%?} ;;
    2) jwt_b64=$jwt_b64== ;;
    3) jwt_b64=$jwt_b64= ;;
  esac
  printf '%s' "$jwt_b64" | base64 -d 2>/dev/null | LC_ALL=C tr -d '\000-\037' | LC_ALL=C grep -q -E '[{].*"alg"[[:space:]]*:'
}
jwt_in_run() {
  jwt_rest=$1
  while :; do
    case $jwt_rest in *.*.*) ;; *) return 1 ;; esac
    jwt_part=${jwt_rest%%.*}
    jwt_rest=${jwt_rest#*.}
    for jwt_offset in 0 1 2 3; do
      [ -n "$jwt_part" ] || break
      if jwt_header "$jwt_part"; then return 0; fi
      jwt_part=${jwt_part#?}
    done
  done
}
if [ "$status" -eq 0 ]; then
  git_without_helper=ok
else
  case $control in
    *"$nl"*) refusal= ;;
    *) refusal=$control ;;
  esac
  if [ -n "$refusal" ] && printf '%s\n' "$refusal" | LC_ALL=C grep -q -E '^fatal: could not read (Username|Password) for '"'"'[^'"'"']*'"'"': terminal prompts disabled$'; then
    git_without_helper=refused
  else
    git_without_helper=failed
    first=$(printf '%s\n' "$control" | LC_ALL=C sed -n 1p | LC_ALL=C tr -d '\000-\037\177' |
      LC_ALL=C sed -E 's/(gh[pousr]_|github_pat_)[A-Za-z0-9_.-]+/\1***/g; s#(://)[^/@[:space:]]+@#\1***@#g')
    for jwt_run in $(printf '%s\n' "$first" | LC_ALL=C grep -o -E '[A-Za-z0-9_-]*[.][A-Za-z0-9_-]*[.][A-Za-z0-9_.-]*' || true); do
      if jwt_in_run "$jwt_run"; then
        first=${first%%"$jwt_run"*}'***'${first#*"$jwt_run"}
      fi
    done
    git_without_helper_error="exit $status: ${first:-no stderr}"
  fi
fi
`

type setupMarker struct {
	role, incarnation, cwd, uid, ppid, gitFrom, helper, helperCount, helperEffective, helperLines, git string
	gitWithoutHelper, gitWithoutHelperError                                                            string
}

func liveSetup(repo ghrepo.Repository) []string {
	return []string{"/bin/sh", "-c", liveSetupScript, "stage4a-setup", "https://github.com/" + repo.String()}
}

func parseSetupMarker(line string) (setupMarker, error) {
	record, fields, err := setupMarkerFields(line)
	if err != nil {
		return setupMarker{}, fmt.Errorf("setup marker %q: %w", line, err)
	}
	if len(fields) == 0 || fields[len(fields)-1][0] != "git_without_helper_error" {
		return setupMarker{}, fmt.Errorf("setup marker %q has no git_without_helper_error", line)
	}
	controlError := fields[len(fields)-1][1]
	fields = fields[:len(fields)-1]
	if len(fields) != 10 || !strings.HasPrefix(record, "setup:") {
		return setupMarker{}, fmt.Errorf("setup marker %q is not one setup record", line)
	}
	role, incarnation, found := strings.Cut(strings.TrimPrefix(record, "setup:"), ":")
	if !found || role == "" || incarnation == "" {
		return setupMarker{}, fmt.Errorf("setup marker %q has no role and incarnation", line)
	}
	marker := setupMarker{role: role, incarnation: incarnation, gitWithoutHelperError: controlError}
	for _, field := range fields {
		name, value := field[0], field[1]
		if value == "" {
			return setupMarker{}, fmt.Errorf("setup marker %q has malformed field %q", line, name)
		}
		switch name {
		case "cwd":
			if marker.cwd != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats cwd", line)
			}
			marker.cwd = value
		case "uid":
			if marker.uid != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats uid", line)
			}
			marker.uid = value
		case "ppid":
			if marker.ppid != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats ppid", line)
			}
			marker.ppid = value
		case "git_from":
			if marker.gitFrom != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats git_from", line)
			}
			marker.gitFrom = value
		case "helper":
			if marker.helper != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats helper", line)
			}
			marker.helper = value
		case "helper_count":
			if marker.helperCount != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats helper_count", line)
			}
			marker.helperCount = value
		case "helper_effective":
			if marker.helperEffective != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats helper_effective", line)
			}
			marker.helperEffective = value
		case "helper_lines":
			if marker.helperLines != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats helper_lines", line)
			}
			marker.helperLines = value
		case "git":
			if marker.git != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats git", line)
			}
			marker.git = value
		case "git_without_helper":
			if marker.gitWithoutHelper != "" {
				return setupMarker{}, fmt.Errorf("setup marker %q repeats git_without_helper", line)
			}
			marker.gitWithoutHelper = value
		default:
			return setupMarker{}, fmt.Errorf("setup marker %q has unknown field %q", line, name)
		}
	}
	if marker.cwd == "" || marker.uid == "" || marker.ppid == "" || marker.gitFrom == "" || marker.helper == "" || marker.helperCount == "" || marker.helperEffective == "" || marker.helperLines == "" {
		return setupMarker{}, fmt.Errorf("setup marker %q is incomplete", line)
	}
	if marker.git != "ok" && marker.git != "failed" {
		return setupMarker{}, fmt.Errorf("setup marker %q has git outcome %q, want ok or failed", line, marker.git)
	}
	if !slices.Contains([]string{"ok", "refused", "failed"}, marker.gitWithoutHelper) {
		return setupMarker{}, fmt.Errorf("setup marker %q has git_without_helper %q, want ok, refused or failed", line, marker.gitWithoutHelper)
	}
	if (marker.gitWithoutHelper == "failed") != (marker.gitWithoutHelperError != "") {
		return setupMarker{}, fmt.Errorf("setup marker %q has git_without_helper %s with git_without_helper_error %q: a failed control names its error, and only it does", line, marker.gitWithoutHelper, marker.gitWithoutHelperError)
	}
	if marker.helper != "expected" && marker.helper != "other" {
		return setupMarker{}, fmt.Errorf("setup marker %q has helper classification %q", line, marker.helper)
	}
	for _, field := range []struct {
		name, value string
	}{{"helper_count", marker.helperCount}, {"helper_effective", marker.helperEffective}, {"helper_lines", marker.helperLines}} {
		if _, err := strconv.ParseUint(field.value, 10, 64); err != nil {
			return setupMarker{}, fmt.Errorf("setup marker %q has non-numeric %s %q", line, field.name, field.value)
		}
	}
	return marker, nil
}

var setupMarkerPathFields = map[string]bool{"cwd": true, "git_from": true}

func setupMarkerFields(line string) (record string, fields [][2]string, err error) {
	record, rest, found := strings.Cut(line, " ")
	if !found {
		return line, nil, nil
	}
	for {
		name, after, found := strings.Cut(rest, "=")
		if !found || name == "" || strings.Contains(name, " ") {
			return "", nil, fmt.Errorf("malformed field %q", rest)
		}
		if name == "git_without_helper_error" {
			return record, append(fields, [2]string{name, after}), nil
		}
		var value string
		if setupMarkerPathFields[name] {
			digits, path, found := strings.Cut(after, ":")
			bytes, err := strconv.Atoi(digits)
			if !found || digits == "" || strings.Trim(digits, "0123456789") != "" || err != nil || bytes > len(path) {
				return "", nil, fmt.Errorf("path field %s is not its length in bytes, a ':' and the path: %q", name, after)
			}
			value, rest = path[:bytes], path[bytes:]
		} else if end := strings.IndexByte(after, ' '); end >= 0 {
			value, rest = after[:end], after[end:]
		} else {
			value, rest = after, ""
		}
		fields = append(fields, [2]string{name, value})
		if rest == "" {
			return record, fields, nil
		}
		if rest[0] != ' ' || len(rest) == 1 {
			return "", nil, fmt.Errorf("field %s runs on past its value: %q", name, rest)
		}
		rest = rest[1:]
	}
}

func setupHelperProblem(marker setupMarker) error {
	if marker.helper == "expected" {
		return nil
	}
	return fmt.Errorf("setup helper classification %q with count %s, effective %s and lines %s, want expected", marker.helper, marker.helperCount, marker.helperEffective, marker.helperLines)
}

func setupGitProblem(marker setupMarker) error {
	inClone := marker.gitFrom == marker.cwd || strings.HasPrefix(marker.gitFrom, strings.TrimSuffix(marker.cwd, "/")+"/")
	switch {
	case !strings.HasPrefix(marker.gitFrom, "/") || inClone:
		return fmt.Errorf("setup ls-remote ran in %q, want an absolute directory outside the setup's directory %q", marker.gitFrom, marker.cwd)
	case marker.git != "ok":
		return fmt.Errorf("setup ls-remote from %s with the role's helper: git=%s, want ok", marker.gitFrom, marker.git)
	case marker.gitWithoutHelper == "refused":
		return nil
	case marker.gitWithoutHelper == "failed":
		return fmt.Errorf("the negative control failed for another reason: %s", marker.gitWithoutHelperError)
	default:
		return fmt.Errorf("the negative control succeeded without the role's helper (git_without_helper=%s), want refused: the repository does not need the helper's credential", marker.gitWithoutHelper)
	}
}
