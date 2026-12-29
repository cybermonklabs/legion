package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestLoadReadsTheHooks(t *testing.T) {
	path := writeConfigFile(t, minimalFile+`hooks:
  - name: stuck
    on: work_back
    moves: any
    every: 3
    roles: [implementer, tester]
    prompt: Say what the round missed.
  - name: back-to-implementing
    on: work_back
    moves: [reviewing-implementing, testing-implementing]
    every: 2
    roles: [implementer]
    prompt_file: hooks/back-to-implementing.md
`)

	cfg, err := Load(path, noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []Hook{
		{
			Name: "stuck", On: HookEventWorkBack, Every: 3,
			Roles:  []claim.Role{claim.RoleImplementer, claim.RoleTester},
			Prompt: "Say what the round missed.",
		},
		{
			Name: "back-to-implementing", On: HookEventWorkBack, Every: 2,
			Moves:      []string{"reviewing-implementing", "testing-implementing"},
			Roles:      []claim.Role{claim.RoleImplementer},
			PromptFile: filepath.Join(filepath.Dir(path), "hooks/back-to-implementing.md"),
		},
	}
	if !reflect.DeepEqual(cfg.Hooks, want) {
		t.Errorf("Hooks = %+v, want %+v", cfg.Hooks, want)
	}
}

func TestLoadRunsTheShippedHookWithoutTheKey(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []Hook{{
		Name: "work-back", On: "work_back", Every: 5,
		Roles:  []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer},
		Prompt: DefaultWorkBackPrompt,
	}}
	if !reflect.DeepEqual(cfg.Hooks, want) {
		t.Errorf("Hooks without the key = %+v, want the shipped hook %+v", cfg.Hooks, want)
	}
	if DefaultWorkBackPrompt == "" {
		t.Error("the shipped hook carries no words, so it would put nothing in front of its roles")
	}

	off, err := Load(writeConfigFile(t, minimalFile+"hooks: []\n"), noEnv)
	if err != nil {
		t.Fatalf("Load an empty hooks list: %v", err)
	}
	if len(off.Hooks) != 0 {
		t.Errorf("Hooks on `hooks: []` = %+v, want no hook", off.Hooks)
	}
}

func aHook(mappings string) string { return minimalFile + "hooks: [" + mappings + "]\n" }

func TestAHookNamesAMoveOfAnyOrder(t *testing.T) {
	for _, move := range []string{"testing-reviewing", "reviewing-implementing", "step-implementing", "implementing-step", "step-step",
		"testing-testing", "reviewing-reviewing", "implementing-implementing"} {
		cfg, err := Load(writeConfigFile(t, aHook("{name: stuck, on: work_back, every: 1, moves: ["+move+"], roles: [tester], prompt: Words.}")), noEnv)
		if err != nil {
			t.Fatalf("Load(moves: [%s]): %v", move, err)
		}
		if len(cfg.Hooks) != 1 || !reflect.DeepEqual(cfg.Hooks[0].Moves, []string{move}) {
			t.Fatalf("Hooks of moves: [%s] = %+v, want the one move", move, cfg.Hooks)
		}
	}
	_, err := Load(writeConfigFile(t, aHook("{name: stuck, on: work_back, every: 1, moves: [planning-planning], roles: [tester], prompt: Words.}")), noEnv)
	want := `hooks[0].moves entry 1 is no move the daemon counts: a move is written "<from>-<to>", two workflow phases, which differ but in a step that runs again at its own place: step-step, implementing-implementing, testing-testing or reviewing-reviewing`
	if err == nil || err.Error() != want {
		t.Fatalf("Load(moves: [planning-planning]) error = %v, want %q", err, want)
	}
}

func TestAHookNamingAMoveNoLineMakesBackIsRefused(t *testing.T) {
	noLine := []string{
		"planning-retro", "implementing-retro", "testing-retro", "reviewing-retro", "accepting-retro",
		"planning-merging", "implementing-merging", "testing-merging", "reviewing-merging", "accepting-merging",
		"retro-merging", "implementing-testing", "implementing-reviewing", "implementing-accepting",
		"step-retro", "step-merging",
	}
	loaded := 0
	for _, move := range phase.MovePairs() {
		_, err := Load(writeConfigFile(t, aHook("{name: stuck, on: work_back, every: 1, moves: ["+move+"], roles: [tester], prompt: Words.}")), noEnv)
		if !slices.Contains(noLine, move) {
			if err != nil {
				t.Errorf("Load(moves: [%s]): %v, want the move back loaded", move, err)
			}
			loaded++
			continue
		}
		why := "retro and merging end every line, and every tester, reviewer and acceptance step comes after the implementer's"
		want := fmt.Sprintf(`hooks[0].moves names %q, which no task's line makes as a move back, so the hook would never fire: %s`, move, why)
		if err == nil || err.Error() != want {
			t.Errorf("Load(moves: [%s]) error = %v, want %q", move, err, want)
		}
	}
	if loaded != 44 {
		t.Errorf("%d pairs were read as moves back, want 44", loaded)
	}
}

func TestReadHookPromptNamesTheHookAndThePathWhereEachHasItsShape(t *testing.T) {
	for _, tc := range []struct {
		name, hook, promptFile string
		blank                  bool
		want                   func(path string) string
	}{
		{name: "a name and a path of their shapes", hook: "stuck", promptFile: "prompts/missing.md",
			want: func(path string) string {
				return "hook stuck prompt_file " + path + " could not be read: open " + path + ": no such file or directory"
			}},
		{name: "a name of the role grammar", hook: "back-to-implementing", promptFile: "prompts/missing.md",
			want: func(path string) string {
				return "hook back-to-implementing prompt_file " + path + " could not be read: open " + path + ": no such file or directory"
			}},
		{name: "a name of no name's shape", hook: "Stuck", promptFile: "prompts/missing.md",
			want: func(path string) string {
				return "hooks[0].prompt_file " + path + " could not be read: open " + path + ": no such file or directory"
			}},
		{name: "a path of no path's shape", hook: "stuck", promptFile: "Prompts/Missing.md",
			want: func(string) string {
				return "hook stuck prompt_file names a file that could not be read: it does not exist"
			}},
		{name: "a blank file named in a path's shape", hook: "stuck", promptFile: "prompts/blank.md", blank: true,
			want: func(path string) string { return "hook stuck prompt_file " + path + " is empty" }},
		{name: "a blank file named in no path's shape", hook: "stuck", promptFile: "Prompts/Blank.md", blank: true,
			want: func(string) string { return "hook stuck prompt_file names a file that is empty" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := writeConfigFile(t, aHook("{name: "+tc.hook+", on: work_back, every: 1, roles: [implementer], prompt_file: "+tc.promptFile+"}"))
			path := filepath.Join(filepath.Dir(config), tc.promptFile)
			if tc.blank {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(" \n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := Load(config, noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			_, err = ReadHookPrompt(0, cfg.Hooks[0])
			if want := tc.want(path); err == nil || err.Error() != want {
				t.Fatalf("ReadHookPrompt = %v, want %q", err, want)
			}
			if strings.Contains(tc.promptFile, "P") && strings.Contains(err.Error(), filepath.Base(path)) {
				t.Fatalf("ReadHookPrompt = %v names the path written in no path's shape", err)
			}
		})
	}
}
