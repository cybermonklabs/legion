package dispatchtool

import (
	"strings"
	"testing"
)

func TestAllowListRefusesEachClassAndLetsTheRestRun(t *testing.T) {
	t.Parallel()
	const (
		process     = "because it starts the caller-named command as a host process outside Codex's sandbox; and it creates a unix socket on the host at the caller-named --socket path"
		signIn      = "because it replaces the machine's shared device sign-in at the secrets broker for every session on this host; and it replaces the shared device-login file"
		credential  = "because it prints this machine's live Envoy credential, which the tool's answer would carry into the model's context"
		daemon      = "because it signs its request to the Legion daemon with the key of a process that Legion started, and an agent that Legion started runs it in its shell"
		apiWrite    = "is not allowed through Codex's dispatch tool because it can send a write whose body names another session as actor; use the named dispatch command for writes, or omit --method to send a GET"
		jobResult   = "is not allowed through Codex's dispatch tool because it records a CI job result outside the calling session; omit --project to record an issue check result as this session"
		retired     = "its new form is a write through dispatch api, which this tool refuses"
		unsupported = "is not supported by Codex's dispatch tool. dispatch --help lists CLI commands, not this tool's allowed list; proxy serve and auth login require a terminal"
	)
	for _, row := range []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"--help"}, ""},
		{[]string{"-h"}, ""},
		{[]string{"help", "issue", "close"}, ""},
		{[]string{"--version"}, ""},
		{[]string{"issue", "list", "--project", "INFRA", "--ready"}, ""},
		{[]string{"issue", "update", "INFRA-1", "--needs", "INFRA-2"}, ""},
		{[]string{"issue", "claim", "INFRA-1"}, ""},
		{[]string{"issue", "--title", "Fix the queue", "--project", "INFRA"}, ""},
		{[]string{"issue", "blocker", "add", "--issue", "INFRA-1"}, ""},
		{[]string{"issue-update", "--issue", "INFRA-1", "--status", "done"}, ""},
		{[]string{"ask", "create", "--question", "Ship it?"}, ""},
		{[]string{"comment", "reply", "c1", "--body-file", "-"}, ""},
		{[]string{"message", "--issue", "INFRA-1", "--body", "done"}, ""},
		{[]string{"read", "INFRA-1/spec@v3"}, ""},
		{[]string{"search", "merge", "queue"}, ""},
		{[]string{"api", "--path", "/api/v2/issues/INFRA-1"}, ""},
		{[]string{"lenses", "--on", "dispatch://INFRA-1/spec"}, ""},
		{[]string{"result", "record", "--issue", "INFRA-1", "--check", "c1", "--verdict", "pass"}, ""},
		{[]string{"result", "list", "--project", "INFRA"}, ""},
		{[]string{"result", "--issue", "INFRA-1", "--check", "c1"}, ""},
		{[]string{"artifact", "check", "INFRA-1"}, ""},
		{[]string{"merge-bot", "shadow", "view", "--repo", "r", "--day", "2027-01-02"}, ""},
		{[]string{"setting", "set", "delivery", "{}"}, ""},
		{[]string{"task", "start"}, ""},
		{[]string{"task", "wait", "--until", "ci"}, ""},
		{[]string{"task", "report", "--body-file", "-"}, ""},
		{[]string{"task"}, ""},
		{[]string{"task", "--help"}, ""},
		{[]string{"auth", "view"}, ""},
		{[]string{"agent", "view"}, ""},
		{[]string{"report", "--body-file", "-"}, ""},
		{[]string{"start-task"}, ""},

		{[]string{"proxy", "serve", "--", "sh"}, `dispatch: subcommand "proxy" is not allowed through Codex's dispatch tool ` + process},
		{[]string{"proxy", "--socket", "/tmp/s", "--", "sh"}, process},
		{[]string{"auth", "login"}, `dispatch: subcommand "auth login" is not allowed through Codex's dispatch tool ` + signIn},
		{[]string{"login", "--reason", "x"}, `dispatch: subcommand "login" is not allowed through Codex's dispatch tool ` + signIn},
		{[]string{"auth", "--reason=x", "login"}, signIn},
		{[]string{"envoy-credential", "--method", "GET", "--url", "https://envoy.example"}, credential},
		{[]string{"envoy-request", "sign", "--method", "GET", "--url", "https://envoy.example"}, `dispatch: subcommand "envoy-request" is not allowed through Codex's dispatch tool ` + credential},
		{[]string{"issue", "close", "INFRA-1", "--reason", "merged"}, `dispatch: subcommand "issue close" is not allowed through Codex's dispatch tool ` + daemon},
		{[]string{"plan", "register", "INFRA-1/plan@v2"}, daemon},
		{[]string{"task", "take", "t1", "--issue", "INFRA-1"}, daemon},
		{[]string{"task", "take", "--task", "t1", "--issue", "INFRA-1"}, daemon},
		{[]string{"request-close", "--issue", "INFRA-1"}, daemon},
		{[]string{"plan-register", "--issue", "INFRA-1"}, daemon},
		{[]string{"issue", "--reason=merged", "close", "INFRA-1"}, daemon},
		{[]string{"issue", "--json", "close", "INFRA-1"}, daemon},
		{[]string{"task", "--dry-run", "take", "t1"}, daemon},
		{[]string{"api", "--path", "/x", "--method", "POST"}, "dispatch: api --method " + apiWrite},
		{[]string{"api", "--method=GET", "--path", "/x"}, "dispatch: api --method " + apiWrite},
		{[]string{"api", "--path", "/x", "--method-file", "method.txt"}, "dispatch: api --method-file " + apiWrite},
		{[]string{"lens", "--issue", "INFRA-1"}, retired},
		{[]string{"finding"}, retired},
		{[]string{"settle", "--issue", "INFRA-1"}, retired},
		{[]string{"premortem-convert"}, retired},
		{[]string{"result", "record", "--project", "INFRA"}, "dispatch: result record --project " + jobResult},
		{[]string{"result", "record", "--project-file=p"}, "dispatch: result record --project-file " + jobResult},
		{[]string{"result", "--project", "INFRA", "--check", "c1"}, "dispatch: result --project " + jobResult},
		{[]string{"result", "--check=c1", "record", "--project", "INFRA"}, jobResult},
		{[]string{"task", "start", "--task", "t1"}, "dispatch: task start does not accept extra arguments"},
		{[]string{"task", "start", "--help"}, "dispatch: task start does not accept extra arguments"},
		{[]string{"frobnicate"}, `dispatch: subcommand "frobnicate" ` + unsupported},
		{[]string{"--json", "issue", "close", "INFRA-1"}, `dispatch: subcommand "--json" ` + unsupported},
		{[]string{"--version", "issue", "close", "INFRA-1"}, unsupported},
		{[]string{"auth", "logout"}, `dispatch: subcommand "auth logout" ` + unsupported},
		{[]string{"task", "resume"}, `dispatch: subcommand "task resume" ` + unsupported},
		{[]string{"plan", "list"}, `dispatch: subcommand "plan list" ` + unsupported},
		{[]string{"completion", "bash"}, unsupported},
		{[]string{"issue close", "INFRA-1"}, `dispatch: pass each word of the subcommand as a separate element instead of "issue close"`},
	} {
		got := refusal(row.args)
		if row.want == "" && got != "" {
			t.Errorf("%q was refused: %s", row.args, got)
		}
		if row.want != "" && !strings.Contains(got, row.want) {
			t.Errorf("%q gave %q; want a refusal that holds %q", row.args, got, row.want)
		}
	}
}

func TestEachRefusedPathHasItsGroupInTheTable(t *testing.T) {
	t.Parallel()
	for path := range commands {
		words := strings.Fields(path)
		for n := 1; n < len(words); n++ {
			if _, ok := commands[strings.Join(words[:n], " ")]; !ok {
				t.Errorf("%q has no entry for its group %q, so a flag before its verb would hide it", path, strings.Join(words[:n], " "))
			}
		}
	}
}
