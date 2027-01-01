package launcher

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/omprules"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

// CheckLaunchRules refuses a start whose Oh My Pi would run without the launch rules that the start
// carries or names. The daemon sends both or neither: a rule as a start file under omprules.Dir,
// and that directory among the generation's private files as a --extension of the agent's command
// (launcherCommand and agentArgv, internal/runtime/sandbox). A start whose files hold such a rule
// while its command names no such extension of its generation, or whose command names an omprules.Dir
// extension (of any generation) while its files hold no rule, is refused, and the error names the
// rule and the extension; privateDir is where the role sees the generation's files. A start that
// does neither, as every start of a Claude Code or Codex role, of an older daemon or to an older
// launcher does, passes unchanged.
func CheckLaunchRules(command shimwire.LauncherStart, privateDir string) error {
	suffix := "/" + shimwire.GenerationDir(command.Generation) + "/" + omprules.Dir
	named, stray := false, ""
	for i, word := range command.Argv {
		value, joined := strings.CutPrefix(word, "--extension=")
		if !joined && word == "--extension" && i+1 < len(command.Argv) {
			value, joined = command.Argv[i+1], true
		}
		switch {
		case !joined:
		case strings.HasSuffix(value, suffix):
			named = true
		case filepath.Base(value) == omprules.Dir && stray == "":
			stray = value
		}
	}
	var rules []string
	for name := range command.Files {
		if strings.HasPrefix(name, omprules.Dir+"/rules/") && strings.HasSuffix(name, ".md") {
			rules = append(rules, name)
		}
	}
	slices.Sort(rules)
	extension := filepath.Join(privateDir, omprules.Dir)
	switch {
	case len(rules) != 0 && !named:
		return fmt.Errorf("the start's files hold the Oh My Pi rule %s, but the agent's command names no --extension %s, so Oh My Pi would start without it",
			strings.Join(rules, ", "), extension)
	case len(rules) == 0 && (named || stray != ""):
		given := extension
		if !named {
			given = stray
		}
		return fmt.Errorf("the agent's command names the rule extension %s, but the start's files hold no rule under %s/rules/ (this build's legiond sends %s), so Oh My Pi would start without it",
			given, omprules.Dir, strings.Join(slices.Sorted(maps.Keys(omprules.Files())), ", "))
	}
	return nil
}
