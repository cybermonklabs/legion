package clikit

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// Right names a right that the caller's credential must hold to use a command, such as person.
type Right string

// NoRight declares that a command needs no right. The help always lists such a command.
const NoRight Right = "none"

func (p *Program) leftOut(under *cobra.Command) []*cobra.Command {
	if p.showAll {
		return nil
	}
	var needing []*cobra.Command
	walk(under, func(cmd *cobra.Command) {
		if right := p.decls[cmd].Right; !cmd.Hidden && right != "" && right != NoRight {
			needing = append(needing, cmd)
		}
	})
	if len(needing) == 0 {
		return nil
	}
	var held []Right
	if p.HeldRights != nil {
		var known bool
		if held, known = p.HeldRights(); !known {
			return nil
		}
	}
	return slices.DeleteFunc(needing, func(cmd *cobra.Command) bool { return slices.Contains(held, p.decls[cmd].Right) })
}

func (p *Program) completionLeftOut(words []string) []*cobra.Command {
	plantRead("completion-filter")
	if len(words) == 0 {
		return nil
	}
	cmd, rest, err := p.Root.Find(words[:len(words)-1])
	if err != nil {
		return nil
	}
	cmd.InitDefaultHelpFlag()
	if err := cmd.ParseFlags(rest); err != nil {
		return nil
	}
	operands := cmd.Flags().Args()
	if cmd.Parent() == p.Root && cmd.Name() == "help" {
		target, extra, err := p.Root.Find(operands)
		if err != nil || len(extra) != 0 {
			return nil
		}
		cmd, operands = target, nil
	}
	if !cmd.HasSubCommands() || len(operands) != 0 {
		return nil
	}
	p.Settings.endParsing()
	return p.leftOut(cmd)
}

func hide(commands []*cobra.Command) (restore func()) {
	for _, cmd := range commands {
		cmd.Hidden = true
	}
	return func() {
		for _, cmd := range commands {
			cmd.Hidden = false
		}
	}
}

func (p *Program) rightsLine(left []*cobra.Command) string {
	var rights []string
	for _, cmd := range left {
		if right := string(p.decls[cmd].Right); !slices.Contains(rights, right) {
			rights = append(rights, right)
		}
	}
	slices.Sort(rights)
	count, noun := fmt.Sprintf("%d more commands need", len(left)), "rights"
	if len(left) == 1 {
		count = "1 more command needs"
	}
	if len(rights) == 1 {
		noun = "right"
	}
	return fmt.Sprintf("%s the %s %s: %s help --all", count, noun, strings.Join(rights, ", "), p.Root.Name())
}
