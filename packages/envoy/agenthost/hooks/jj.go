package hooks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
)

var attributionIssue = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
var attributionEmail = regexp.MustCompile(`^[^\s\p{Cc}"'\\@]+@[^\s\p{Cc}"'\\]+$`)

func (h hook) jjAttribution(ctx context.Context, session, state string) string {
	if !validSession(session) {
		return ""
	}
	overlay := filepath.Join(state, "omp-attribution-"+session+".toml")
	active := h.env("JJ_CONFIG")
	var base []string
	for _, entry := range filepath.SplitList(active) {
		if entry == overlay {
			return active
		}
		name := filepath.Base(entry)
		if entry != "" && !(strings.HasPrefix(name, "omp-attribution-") && strings.HasSuffix(name, ".toml")) {
			base = append(base, entry)
		}
	}
	if len(base) == 0 {
		lookup, cancel := context.WithTimeout(ctx, smallerTimeout(h.env("CLAUDE_ENVOY_JJ_CHAIN_TIMEOUT_MS"), 200*time.Millisecond))
		defer cancel()
		cmd := exec.CommandContext(lookup, "jj", "config", "path", "--user")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			if line != "" {
				base = append(base, line)
			}
		}
	}
	if len(base) == 0 {
		return ""
	}
	trailers := []string{"Omp-Session: " + session}
	if role := h.env("LEGION_ROLE"); slices.Contains([]string{"architect", "planner", "implementer", "tester", "reviewer", "merger", "controller", "acceptance", "retro"}, role) {
		trailers = append(trailers, "Legion-Role: "+role)
	}
	var text strings.Builder
	text.WriteString("[templates]\n")
	fmt.Fprintf(&text, "commit_trailers = '\"%s\"'\n", strings.Join(trailers, `\n`))
	text.WriteString("revert_description = '''\nconcat(\n  'Revert \"' ++ description.first_line() ++ '\"' ++ \"\\n\",\n  \"\\n\",\n  \"This reverts commit \" ++ commit_id ++ \".\\n\",\n  \"\\n\",\n")
	for _, trailer := range trailers {
		fmt.Fprintf(&text, "  \"%s\\n\",\n", trailer)
	}
	text.WriteString(")\n'''\n")
	source := `trailers.any(|t| t.key() == "Legion-Role")`
	if email := h.env("JJ_EMAIL"); attributionEmail.MatchString(email) && strings.IndexFunc(email, unicode.IsSpace) < 0 {
		source = fmt.Sprintf("(%s || author.email() == \"%s\")", source, email)
	}
	fmt.Fprintf(&text, "duplicate_description = '''\nconcat(\n  description,\n  if(description && %s, concat(\n    if(!trailers, \"\\n\"),\n", source)
	for _, trailer := range trailers {
		key, value, _ := strings.Cut(trailer, ": ")
		fmt.Fprintf(&text, "    if(!trailers.any(|t| t.key() == \"%s\" && t.value() == \"%s\"), \"%s\\n\"),\n", key, value, trailer)
	}
	text.WriteString("  )),\n)\n'''\n")
	if issue := h.env("LEGION_ISSUE_TRAILER"); attributionIssue.MatchString(issue) {
		if repo := jjRepository(h.env("LEGION_WORKSPACE")); repo != "" && strings.IndexFunc(repo, unicode.IsControl) < 0 {
			quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(repo)
			fmt.Fprintf(&text, "\n[[--scope]]\n--when.repositories = [\"%s\"]\n[--scope.templates]\ncommit_trailers = '\"%s\\nDispatch: %s\"'\n", quoted, strings.Join(trailers, `\n`), issue)
		}
	}
	if err := writeAtomic(overlay, []byte(text.String())); err != nil {
		h.warn("could not export the jj attribution — %v", err)
		return ""
	}
	return strings.Join(append(base, overlay), string(os.PathListSeparator))
}

func jjRepository(workspace string) string {
	if workspace == "" {
		return ""
	}
	workspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return ""
	}
	store := filepath.Join(workspace, ".jj", "repo")
	info, err := os.Stat(store)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		path, err := readLimited(store)
		if err != nil {
			return ""
		}
		store = strings.TrimSpace(string(path))
		if store == "" {
			return ""
		}
		if !filepath.IsAbs(store) {
			store = filepath.Join(workspace, ".jj", store)
		}
	}
	resolved, _ := filepath.EvalSymlinks(store)
	return resolved
}
