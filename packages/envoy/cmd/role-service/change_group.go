package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
)

const changeGroup = "change-group"

type groupChange struct {
	keys   []string
	change rolestore.GroupChange
}

func (c groupChange) notesALoss() bool {
	return !c.change.LeasesLostAt.IsZero() || !c.change.RestoredAt.IsZero()
}

func runChangeGroup(ctx context.Context, args, environ []string, stdout, stderr io.Writer) int {
	asked, err := readGroupChange(args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: %v\n", name, changeGroup, err)
		return 2
	}
	values, err := server.ReadSettings(environ)
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: %v\n", name, changeGroup, err)
		return 2
	}
	conn, err := server.ConnectStores(ctx, values, slog.New(slog.NewTextHandler(stderr, nil)))
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: nothing is written: %v\n", name, changeGroup, err)
		return 1
	}
	defer conn.Close()
	if err := server.HubServes(ctx, conn); err != nil {
		fmt.Fprintf(stderr, "%s %s: nothing is written: %v\n", name, changeGroup, err)
		return 1
	}
	return asked.apply(ctx, func(ctx context.Context, key string) (rolestore.GroupWrite, error) {
		return rolestore.ChangeGroup(ctx, conn, key, asked.change)
	}, stdout, stderr)
}

func readGroupChange(args []string, stdout io.Writer) (groupChange, error) {
	flags := flag.NewFlagSet(name+" "+changeGroup, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	group := flags.String("group", "both", "the group whose record changes: `small`, rest or both")
	leasesLost := flags.Bool("leases-lost", false, "note that the leases were lost: the time is now")
	storeLost := flags.Bool("store-lost", false, "note that another store was lost or has to be restored: the time is now")
	side := flags.String("side", "", "the side of the group, `listener` or service, for a record that has to be written again since none counts; it moves no group; name the group")
	list := flags.String("roles", "", "the roles of the small group, as `project.role` with a comma between two, or \"\" for none; refused while the two groups are on different sides, and while their places in the listeners' log differ and the later one is less than 72 hours old; name the group")
	number := flags.Uint64("number", 0, "the `number` of the record, for a process that has read a higher one than the record gets by itself and follows no lower one; refused if it is lower than that; name the group")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stdout, "usage: %s %s [flags]\n\nChange the record that says who serves a group of roles, and keep what no flag names.\nIt takes the settings of the service. After it has noted a loss it waits %s, and then says that the store can be made.\n\n", name, changeGroup, roleservice.ActLimit)
			flags.SetOutput(stdout)
			flags.PrintDefaults()
		}
		return groupChange{}, err
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	now := time.Now()
	asked := groupChange{change: rolestore.GroupChange{Side: roles.GroupSide(*side), Number: *number}}
	if *leasesLost {
		asked.change.LeasesLostAt = now
	}
	if *storeLost {
		asked.change.RestoredAt = now
	}
	if given["roles"] {
		asked.change.Roles = strings.FieldsFunc(*list, func(r rune) bool { return r == ',' })
	}
	switch *group {
	case "small":
		asked.keys = []string{bus.RoleGroupSmall}
	case "rest":
		asked.keys = []string{bus.RoleGroupRest}
	case "both":
		asked.keys = []string{bus.RoleGroupSmall, bus.RoleGroupRest}
	default:
		return groupChange{}, fmt.Errorf("--group is small, rest or both, not %q", *group)
	}
	switch {
	case flags.NArg() > 0:
		return groupChange{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case given["number"] && *number == 0:
		return groupChange{}, errors.New("--number is above 0")
	case !asked.notesALoss() && !given["side"] && !given["roles"] && !given["number"]:
		return groupChange{}, errors.New("say what changes: --leases-lost, --store-lost, --side, --roles or --number")
	case given["side"] && *side != string(roles.GroupListener) && *side != string(roles.GroupService):
		return groupChange{}, fmt.Errorf("--side is %s or %s, not %q", roles.GroupListener, roles.GroupService, *side)
	case (given["side"] || given["number"]) && !given["group"]:
		return groupChange{}, errors.New("--side and --number need --group")
	case given["roles"] && *group != "small":
		return groupChange{}, errors.New("--roles needs --group small: the other group has no list")
	}
	return asked, nil
}

func (c groupChange) apply(ctx context.Context, change func(ctx context.Context, key string) (rolestore.GroupWrite, error), stdout, stderr io.Writer) int {
	failed := false
	for _, key := range c.keys {
		written, err := change(ctx, key)
		if err != nil {
			failed = true
			fmt.Fprintf(stderr, "%s: no answer says that the record is written: %v\n", key, err)
			continue
		}
		text, _ := roles.EncodeGroup(key, written.Record)
		fmt.Fprintf(stdout, "%s: written: %s\n", key, text)
		if left := written.LeftOut; len(left) > 0 {
			fmt.Fprintf(stdout, "%s: the record has no room for %d void copies of the last move, so a holder can get these messages a second time: %s\n", key, len(left), strings.Join(left, " "))
		}
		if written.ListUncompared {
			from := ""
			if at := written.OtherListFrom; !at.IsZero() {
				from = fmt.Sprintf(" From %s on another list does no harm, and a wrong one cannot be put right before that.", at.Add(time.Second-1).UTC().Format(time.RFC3339))
			}
			fmt.Fprintf(stdout, "%s: no record counted, so nothing compares this list with the one from before the loss. Give the same one: a role that changes groups can lose mail that nobody read.%s\n", key, from)
		}
		switch written.Copy {
		case rolestore.CopyMissing:
			fmt.Fprintf(stdout, "%s: bucket %s does not exist\n", key, bus.RoleGroupsCopyBucket)
		case rolestore.CopyBehind:
			fmt.Fprintf(stdout, "%s: bucket %s did not take the record, and the next minute pass writes it there: %v\n", key, bus.RoleGroupsCopyBucket, written.CopyError)
		}
	}
	switch {
	case failed && c.notesALoss():
		fmt.Fprintln(stderr, "The loss is not noted everywhere. Do not make the store yet: run this command again.")
		return 1
	case failed:
		return 1
	case !c.notesALoss():
		return 0
	}
	until := time.Now().Add(roleservice.ActLimit + time.Second - 1).UTC().Format(time.RFC3339)
	fmt.Fprintf(stdout, "The loss is noted. Waiting until %s, since a process can go by the old record for %s.\n", until, roleservice.ActLimit)
	select {
	case <-time.After(roleservice.ActLimit):
	case <-ctx.Done():
		fmt.Fprintf(stderr, "Stopped during the wait. The loss is noted. Do not make the store before %s.\n", until)
		return 1
	}
	fmt.Fprintln(stdout, "The store can be made now.")
	return 0
}
