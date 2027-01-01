//go:build testhooks

package access

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

// The refusals of SetSlackChannels.
var (
	ErrSlackChannelInput  = errors.New("a Slack channel is named by its id, such as C0123456789")
	ErrSlackChannelsFull  = fmt.Errorf("a project names at most %d Slack channels", MaxSlackChannels)
	ErrSlackChannelShared = errors.New("a Slack channel belongs to one private project")
)

// MaxSlackChannels is how many Slack channels a project names.
const MaxSlackChannels = 16

var slackChannel = regexp.MustCompile(`^[CG][A-Z0-9]{8,20}$`)

// SetSlackChannels replaces the Slack channel ids project key's credentials may post to, sorted
// and with each id named once. The secrets broker reads a private project's Slack channels to
// release the Legion Slack bot token to that project's credentials for those channels alone (R14),
// so only the project's owner writes them: the caller makes that check first, under the project's
// owner lock (LockForAccessWrite). A list different from the one stored, compared sorted, sets
// slack_channels_changed_at in the same update to statement_timestamp(), that update's own start:
// it comes after the project's owner lock and the channel lock are held, so it never precedes a
// lock wait, and two writes of one project are stamped in the order they wrote. The transaction's
// now() would be its start, before those waits. The same list leaves the time.
//
// A Slack channel belongs to one private project. So every call takes the project's owner lock,
// then the channel lock (lockSlackChannels), before it reads anything, and a private project's
// write naming a channel another private project lists is refused with ErrSlackChannelShared,
// which names that project only to a viewer who sees it (refuseSharedSlackChannel); a public
// project's write is never refused for it. by is the person the write records, and viewer what
// the request's own caller sees, as the API resolved it for the request, whom the
// refusal is written for. It appends project.access_changed in tx.
func SetSlackChannels(ctx context.Context, tx pgx.Tx, ev *events.Broker, key string, channels []string, by model.Actor, viewer *model.Viewer) (model.ProjectAccess, model.Event, error) {
	named := make([]string, 0, len(channels))
	for _, channel := range channels {
		id := strings.TrimSpace(channel)
		if !slackChannel.MatchString(id) {
			return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %q", ErrSlackChannelInput, id)
		}
		named = append(named, id)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	if len(named) > MaxSlackChannels {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %d given", ErrSlackChannelsFull, len(named))
	}
	if err := lockProject(ctx, tx, key); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	if err := lockSlackChannels(ctx, tx); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	var visibility string
	err := tx.QueryRow(ctx, `select visibility from projects where key = $1`, key).Scan(&visibility)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("%w: %s", ErrProjectNotFound, key)
	}
	if err != nil {
		return model.ProjectAccess{}, model.Event{}, fmt.Errorf("read the visibility of project %s: %w", key, err)
	}
	if visibility == model.ProjectPrivate {
		if err := refuseSharedSlackChannel(ctx, tx, key, named, viewer); err != nil {
			return model.ProjectAccess{}, model.Event{}, err
		}
	}
	if err := updateProject(ctx, tx, key, `
		update projects set slack_channels = $2,
			slack_channels_changed_at = case
				when array(select stored from unnest(slack_channels) stored order by stored collate "C") = $2::text[]
					then slack_channels_changed_at
				else statement_timestamp()
			end
		where key = $1
	`, named); err != nil {
		return model.ProjectAccess{}, model.Event{}, err
	}
	return appendProjectChange(ctx, tx, ev, key, model.AccessSlackChannelsChanged, "", by)
}

func refuseSharedSlackChannel(ctx context.Context, tx pgx.Tx, key string, channels []string, viewer *model.Viewer) error {
	channel, other, err := SharedSlackChannel(ctx, tx, key, channels)
	if err != nil || channel == "" {
		return err
	}
	refusal := slackChannelShared{channel: channel}
	if viewer != nil && (viewer.All || slices.Contains(viewer.Sees, other)) {
		refusal.other = other
	}
	return refusal
}

type slackChannelShared struct{ channel, other string }

func (refusal slackChannelShared) Error() string {
	if refusal.other == "" {
		return refusal.channel + " is listed by a private project you cannot see"
	}
	return refusal.channel + " is listed by " + refusal.other + ", a private project; " + ErrSlackChannelShared.Error()
}

func (slackChannelShared) Unwrap() error { return ErrSlackChannelShared }

// lockSlackChannels takes, for the rest of tx, the one lock every write of a project's Slack
// channels takes before it reads any project's list, so two writes naming one channel for two
// private projects cannot both read the other's list as it was and both commit. It comes after the
// project's owner lock (lockProject, which LockForAccessWrite also takes) in the order every access
// write takes its locks, and a project's row is written only under that project's owner lock.
func lockSlackChannels(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.TakeOf(&advisorystore.SlackChannels, advisorystore.Exclusive, advisorystore.Transaction).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the Slack channels: %w", err)
	}
	return nil
}

// SharedSlackChannel answers the first of channels, by id, that a private project other than key
// lists, and that project, the first by key when several do; "" for both when none does.
func SharedSlackChannel(ctx context.Context, q store.Queryer, key string, channels []string) (channel, other string, err error) {
	err = q.QueryRow(ctx, `
		select key, c from projects, unnest(slack_channels) c
		where visibility = 'private' and key <> $1 and c = any($2)
		order by c, key limit 1
	`, key, channels).Scan(&other, &channel)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the private projects listing the Slack channels of project %s: %w", key, err)
	}
	return channel, other, nil
}
