package codex_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestTheCallsOfTheLastTurnWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	const (
		build, lint = "make build; make test", "make lint"
		both        = `const r = await tools.exec_command({cmd: "make build"}); text(r);`
	)
	called := func(id, tool, arguments string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","name":%q,"arguments":%q,"call_id":%q}}`, tool, arguments, id)
	}
	runs := func(id, command string) string {
		return called(id, "exec_command", fmt.Sprintf(`{"cmd":%q,"yield_time_ms":30000}`, command))
	}
	scripted := func(id, code string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","input":%q,"call_id":%q}}`, code, id)
	}
	patched := `{"type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","input":"*** Begin Patch","call_id":"call_1"}}`
	answered := func(id, output string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call_output","call_id":%q,"output":%q}}`, id, output)
	}
	finished := func(id, output string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":%q,"output":[{"type":"input_text","text":%q},{"type":"input_text","text":%q}]}}`,
			id, "Script completed\nWall time 1.0 seconds\nOutput:\n", output)
	}
	ended := func(process string, code int) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"call_9","process_id":%q,"exit_code":%d}}}`, process, code)
	}
	still := func(process string) string {
		return "Chunk ID: 30f1\nWall time: 30.0 seconds\nProcess running with session ID " + process + "\nOriginal token count: 0\nOutput:\n"
	}
	const (
		exits   = "Chunk ID: 30f2\nWall time: 4.6 seconds\nProcess exited with code 0\nOriginal token count: 3\nOutput:\n"
		cellOn  = "Script running with cell ID g2:1\nWall time 1.0 seconds\nOutput:\n"
		session = `{"chunk_id":"6f","session_id":45447,"output":""}`
	)
	asks := called("call_2", "write_stdin", `{"session_id":45447,"chars":"","yield_time_ms":30000}`)
	waits := called("call_2", "wait", `{"cell_id":"g2:1","yield_time_ms":30000}`)
	command, other := journal.Call{ID: "call_1", Title: build}, journal.Call{ID: "call_3", Title: lint}
	script := journal.Call{ID: "call_1", Title: "exec: " + both}
	for name, tc := range map[string]struct {
		rows []string
		want []journal.Call
	}{
		"nothing ran":                              {[]string{begun}, nil},
		"a command has no answer":                  {[]string{begun, runs("call_1", build)}, []journal.Call{command}},
		"a command ended":                          {[]string{begun, runs("call_1", build), ended("45447", 0), answered("call_1", exits)}, nil},
		"a command failed":                         {[]string{begun, runs("call_1", build), ended("45447", 2), answered("call_1", exits)}, nil},
		"a command runs on after its first answer": {[]string{begun, runs("call_1", build), answered("call_1", still("45447"))}, []journal.Call{command}},
		"the agent asks for the rest":              {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), asks}, []journal.Call{command}},
		"the agent asked, and it still runs":       {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), asks, answered("call_2", still("45447"))}, []journal.Call{command}},
		"the agent asked, and it ended":            {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), asks, ended("45447", 0), answered("call_2", exits)}, nil},
		"a command ended in the background":        {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), ended("45447", 0)}, nil},
		"Codex ended the command when it died":     {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), ended("45447", -1)}, []journal.Call{command}},
		"the end of the turn took the answer":      {[]string{begun, runs("call_1", build), answered("call_1", "aborted by user after 4.7s")}, []journal.Call{command}},
		"one of two commands ended":                {[]string{begun, runs("call_1", build), runs("call_3", lint), answered("call_1", still("45447")), answered("call_3", still("8032")), ended("45447", 0)}, []journal.Call{other}},
		"a command printed the words of another":   {[]string{begun, runs("call_1", build), ended("45447", 0), answered("call_1", exits+still("7")+session)}, nil},
		"a command of an earlier turn":             {[]string{runs("call_1", build), begun, runs("call_3", lint)}, []journal.Call{other}},
		"the number of an ended process again":     {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), ended("45447", 0), begun, runs("call_3", lint), answered("call_3", still("45447"))}, []journal.Call{other}},
		"a message came while a command ran":       {[]string{begun, runs("call_1", build), steered}, []journal.Call{command}},
		"another tool has no answer":               {[]string{begun, called("call_1", "wait_agent", `{"timeout_ms":3600000}`)}, []journal.Call{{ID: "call_1", Title: "wait_agent"}}},
		"a patch has no answer":                    {[]string{begun, patched}, []journal.Call{{ID: "call_1", Title: "apply_patch: *** Begin Patch"}}},
		"a script has no answer":                   {[]string{begun, scripted("call_1", both)}, []journal.Call{script}},
		"a script ended":                           {[]string{begun, scripted("call_1", both), finished("call_1", "done")}, nil},
		"a script runs on":                         {[]string{begun, scripted("call_1", both), answered("call_1", cellOn)}, []journal.Call{script}},
		"the agent waits for a script":             {[]string{begun, scripted("call_1", both), answered("call_1", cellOn), waits}, []journal.Call{script}},
		"the agent waited for a script":            {[]string{begun, scripted("call_1", both), answered("call_1", cellOn), waits, finished("call_2", "done")}, nil},
		"a script left its command running":        {[]string{begun, scripted("call_1", both), finished("call_1", session)}, []journal.Call{script}},
		"a script left a command that ended":       {[]string{begun, scripted("call_1", both), finished("call_1", session), ended("45447", 0)}, nil},
		"a script printed the ID of a session":     {[]string{begun, scripted("call_1", both), finished("call_1", `{"session_id":"01a2c573"}`)}, nil},
		"a script asked for the rest of a command": {[]string{begun, runs("call_1", build), answered("call_1", still("45447")), scripted("call_3", "text(await tools.write_stdin({session_id: 45447}))"), finished("call_3", session)}, []journal.Call{command}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			keep(t, settings, first, begun, runs("call_0", "make old"))
			keep(t, settings, second, tc.rows...)
			var asked agentrun.Unanswerer = program
			if got, err := asked.Unanswered(conversation); err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("the calls without an answer are %+v (%v), want %+v", got, err, tc.want)
			}
		})
	}
	t.Run("no conversation", func(t *testing.T) {
		t.Parallel()
		program, _ := prepare(t)
		if got, err := program.Unanswered(conversation); err != nil || got != nil {
			t.Errorf("the calls without an answer are %+v (%v), want none", got, err)
		}
	})
	t.Run("a long command", func(t *testing.T) {
		t.Parallel()
		program, settings := prepare(t)
		keep(t, settings, first, begun, runs("call_1", strings.Repeat("é", 3000)))
		got, err := program.Unanswered(conversation)
		if err != nil || len(got) != 1 || got[0].Title != strings.Repeat("é", 2000)+"…" {
			t.Errorf("the calls without an answer are %+v (%v), want one with the first 4000 bytes of its command", got, err)
		}
	})
}
