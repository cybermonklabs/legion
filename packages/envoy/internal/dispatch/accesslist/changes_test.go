//go:build unix && testhooks

package accesslist

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/testwait"
)

type change struct {
	name  string
	notes bool
	write func(context.Context, pgx.Tx, *events.Broker) error
}

func sql(statement string, args ...any) func(context.Context, pgx.Tx, *events.Broker) error {
	return func(ctx context.Context, tx pgx.Tx, _ *events.Broker) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

func pick(random *rand.Rand, from []string) string { return from[random.IntN(len(from))] }

func some(random *rand.Rand, from []string) []string {
	return slices.DeleteFunc(slices.Clone(from), func(string) bool { return random.IntN(2) == 0 })
}

func randomChange(random *rand.Rand) change {
	key, person, group := pick(random, []string{"KITE", "LARK", "WREN"}), pick(random, everybody), pick(random, []string{"crew", "guests", "unused"})
	kind, principal := access.PrincipalPerson, person
	if random.IntN(2) == 0 {
		kind, principal = access.PrincipalGroup, group
	}
	on := func(key string) string { return kind + " " + principal + " on " + key }
	switch random.IntN(14) {
	case 0:
		return change{"own " + key + " by " + person, true, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.SetOwner(ctx, tx, broker, key, person, operator)
			return err
		}}
	case 1, 2, 3:
		return change{"add " + on(key), true, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.AddPrincipal(ctx, tx, broker, key, kind, principal, operator)
			return err
		}}
	case 4, 5:
		return change{"remove " + on(key), true, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.RemovePrincipal(ctx, tx, broker, key, kind, principal, operator)
			return err
		}}
	case 6, 7:
		members := some(random, everybody)
		return change{"group " + group, true, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.PutGroup(ctx, tx, broker, group, pick(random, []string{olga, pavel}), members, operator)
			return err
		}}
	case 8:
		return change{"delete group " + group, true, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, err := access.DeleteGroup(ctx, tx, broker, group, operator)
			return err
		}}
	case 9:
		visibility := pick(random, []string{"public", "private"})
		return change{key + " is " + visibility, false, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.SetVisibility(ctx, tx, broker, key, visibility, operator)
			return err
		}}
	case 10:
		member := model.MemberKinds[random.IntN(len(model.MemberKinds))]
		return change{person + " is " + string(member), false, func(ctx context.Context, tx pgx.Tx, _ *events.Broker) error {
			_, err := access.SetMemberKind(ctx, tx, person, member)
			return err
		}}
	case 11:
		return change{"by SQL: own " + key + " by " + person, true, sql(`update projects set owner = $2 where key = $1`, key, person)}
	case 12:
		if random.IntN(2) == 0 {
			return change{"by SQL: take the people off " + key, true, sql(`delete from project_access where project_key = $1 and principal_kind = 'person'`, key)}
		}
		return change{"by SQL: add " + person + " to " + key, true, sql(`insert into project_access (project_key, principal_kind, principal, added_by, added_at)
			values ($1, 'person', $2, '{}', now()) on conflict do nothing`, key, person)}
	default:
		if random.IntN(2) == 0 {
			return change{"by SQL: take " + person + " out of each group", true, sql(`delete from access_group_members where person = $1`, person)}
		}
		return change{"by SQL: begin a switch of " + key, false, sql(`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			select $1, coalesce(max(revision), 0) + 1, $2, 'olga@example.test', now() from project_privacy_preparations where project_key = $1`,
			key, pick(random, []string{"preparing", "cancelled"}))}
	}
}

func refusal(err error) bool {
	return slices.ContainsFunc([]error{access.ErrOwnerNotAllowed, access.ErrMemberNotFound, access.ErrMemberOwns, access.ErrGroupNotFound},
		func(refused error) bool { return errors.Is(err, refused) })
}

func (r *rig) tables(t *testing.T) (parts string, seen []string) {
	t.Helper()
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), `
		select concat_ws(e'\n',
			(select string_agg(key || ' made ' || extract(epoch from created_at) || ' owner ' || coalesce(owner, '') || ' private ' || (visibility = 'private'), e'\n' order by key) from projects),
			(select string_agg(project_key || ' ' || principal_kind || ' ' || principal, e'\n' order by project_key, principal_kind, principal collate "C") from project_access),
			(select string_agg(name || ' owner ' || owner, e'\n' order by name) from access_groups),
			(select string_agg(group_name || ' member ' || person, e'\n' order by group_name, person collate "C") from access_group_members),
			(select string_agg('limited ' || email, e'\n' order by email collate "C") from people where member_kind = 'restricted'),
			(select string_agg(key || ' switch ' || revision || ' preparing ' || (state = 'preparing' and visibility = 'public'), e'\n' order by key)
				from (select distinct on (project_key) * from project_privacy_preparations order by project_key, revision desc) newest join projects on key = project_key)),
			array(select p.key || ' ' || asked.person from projects p cross join unnest($1::text[]) asked(person) left join people on email = asked.person
				where `+accessrule.PersonSeesProjectSQL("asked.person", "coalesce(member_kind, 'full')", "p")+`
					and (p.visibility = 'private' or coalesce((select state from project_privacy_preparations where project_key = p.key order by revision desc limit 1), '') <> 'preparing'
						or `+accessrule.PersonSeesProjectSQL("asked.person", "'restricted'", "p")+`)
				order by p.key, asked.person collate "C")`, everybody).Scan(&parts, &seen))
	return parts, seen
}

func seenIn(list accesswire.List) []string {
	seen := []string{}
	for _, project := range list.Projects {
		for _, person := range slices.Sorted(slices.Values(everybody)) {
			if list.Sees(person, project.Key) {
				seen = append(seen, project.Key+" "+person)
			}
		}
	}
	return seen
}

func partsOf(list accesswire.List) string {
	var projects, listed, groups, members, limited, switches []string
	for _, project := range list.Projects {
		made := fmt.Sprintf("%d.%06d", project.CreatedAt.Unix(), project.CreatedAt.Nanosecond()/1000)
		projects = append(projects, fmt.Sprintf("%s made %s owner %s private %t", project.Key, made, project.Owner, project.State == accesswire.Private))
		for _, group := range project.Groups {
			listed = append(listed, project.Key+" group "+group)
		}
		for _, person := range project.People {
			listed = append(listed, project.Key+" person "+person)
		}
		if project.Revision > 0 {
			switches = append(switches, fmt.Sprintf("%s switch %d preparing %t", project.Key, project.Revision, project.State == accesswire.Preparing))
		}
	}
	for _, group := range list.Groups {
		groups = append(groups, group.Name+" owner "+group.Owner)
		for _, member := range group.Members {
			members = append(members, group.Name+" member "+member)
		}
	}
	for _, person := range list.Limited {
		limited = append(limited, "limited "+person)
	}
	return strings.Join(slices.Concat(projects, listed, groups, members, limited, switches), "\n")
}

func TestTheListFollows500RandomChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	servers := []*server{r.newServer(t, nil), r.newServer(t, nil)}
	for _, server := range servers {
		server.run(t)
	}
	third, ending := r.newServer(t, nil), make(chan struct{})
	var restarts sync.WaitGroup
	restarts.Go(func() {
		for {
			ctx, stop := context.WithCancel(context.Background())
			ended := make(chan struct{})
			again, err := New(third.config)
			if err != nil {
				panic(err)
			}
			go func() { defer close(ended); again.Run(ctx, nil) }()
			_, over := testwait.Within(ending, 50*time.Millisecond)
			stop()
			<-ended
			if _, now := testwait.Within(ending, 50*time.Millisecond); over || now {
				return
			}
		}
	})
	stopThird := sync.OnceFunc(func() { close(ending); restarts.Wait() })
	t.Cleanup(stopThird)

	random := rand.New(rand.NewPCG(9504, 1))
	follower := r.follower(t)
	follower.ask(t, servers[0])
	before, _ := r.tables(t)
	made := 0
	for made < 500 {
		change := randomChange(random)
		err := writeOn(t.Context(), servers[random.IntN(2)].store, change.write)
		if refusal(err) {
			continue
		}
		require.NoError(t, err, change.name)
		made++
		number := follower.record.Number()
		outcome := follower.ask(t, servers[random.IntN(2)])
		now, seen := r.tables(t)
		switch {
		case now != before:
			require.Equal(t, accesswire.NewList, outcome, "%d: %s", made, change.name)
		case change.notes:
			require.Equal(t, accesswire.Renumbered, outcome, "%d: %s, which found nothing to change", made, change.name)
		default:
			require.Equal(t, accesswire.Current, outcome, "%d: %s, which changed nothing", made, change.name)
			require.Equal(t, number, follower.record.Number())
		}
		require.Equal(t, now, partsOf(follower.list), "%d: %s", made, change.name)
		require.Equal(t, seen, seenIn(follower.list), "%d: %s", made, change.name)
		if made%10 == 0 {
			require.Equal(t, accesswire.Current, follower.ask(t, servers[random.IntN(2)]), "%d: nobody has written since", made)
		}
		before = now
	}

	r.write(t, list("KITE", ana))
	follower.ask(t, servers[0])
	r.write(t, list("KITE", ana))
	require.Equal(t, accesswire.Renumbered, follower.ask(t, servers[1]), "somebody who is on the list is added again")
	stopThird()
	asked := time.Now()
	testwait.Eventually(t, "the list outside to have the follower's number", func() bool { return r.outside(t).Record.Number() == follower.record.Number() })
	require.Less(t, time.Since(asked), 10*time.Second)

	for _, visibility := range []string{"private", "public", "private"} {
		r.write(t, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.SetVisibility(ctx, tx, broker, "LARK", visibility, operator)
			return err
		})
	}
	first := follower.record.Number()
	follower.ask(t, servers[0])
	require.Greater(t, follower.record.Number(), first)
	number := follower.record.Number()
	for _, visibility := range []string{"public", "private"} {
		r.write(t, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
			_, _, err := access.SetVisibility(ctx, tx, broker, "LARK", visibility, operator)
			return err
		})
	}
	require.Equal(t, accesswire.NewList, follower.ask(t, servers[1]), "a switch to private that was taken back and made again")
	require.Greater(t, follower.record.Number(), number)
	for _, server := range append(servers, third) {
		server.requireNoAlert(t)
	}
}
