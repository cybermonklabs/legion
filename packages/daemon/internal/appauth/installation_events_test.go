package appauth

import (
	"slices"
	"testing"
	"time"
)

func listsAt(t *testing.T, r *heldRig, minute int) int {
	t.Helper()
	tick := r.tickAt(time.Duration(minute) * time.Minute)
	tick.built(t)
	return tick.calls.list
}

func TestWithInstallationEventsAnHourListsEachAppsInstallationsOnce(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tokens.HearInstallationEvents()
	var hour heldCounts
	for minute := range 60 {
		tick := r.tickAt(time.Duration(minute) * time.Minute)
		tick.built(t)
		hour.add(tick.calls)
	}
	if want := (heldCounts{list: 2, grant: 18, mint: 18, app: 2, user: 2}); hour != want {
		t.Errorf("over the hour GitHub got %s, want %s: each App's list once at the start with no installation event, and each mint as main sends it", hour, want)
	}
	heldSameMints(t, "the hour", r.github.minted(), heldScopes(2))
}

func TestAnInstallationEventListsEachAppAgainNoSoonerThanFiveMinutesAfterItsListing(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tokens.HearInstallationEvents()
	if got := listsAt(t, r, 0); got != 2 {
		t.Fatalf("minute 0 listed %d times, want each App's list once", got)
	}
	r.clock.set(2 * time.Minute)
	r.tokens.InstallationChanged()
	for minute := 2; minute < 5; minute++ {
		if got := listsAt(t, r, minute); got != 0 {
			t.Fatalf("minute %d, an event at minute 2 and the listing from minute 0: %d lists, want none before the listing's five minutes", minute, got)
		}
	}
	if got := listsAt(t, r, 5); got != 2 {
		t.Fatalf("minute 5: %d lists, want each App's list again once the listing's five minutes end after the event", got)
	}
	if got := listsAt(t, r, 20); got != 0 {
		t.Fatalf("minute 20: %d lists, want none: no event since the listing at minute 5", got)
	}

	r.github.install(heldImplement, "204", "umbrella")
	r.clock.set(30 * time.Minute)
	r.tokens.InstallationChanged()
	tick := r.tickAt(30 * time.Minute)
	tick.built(t)
	if tick.calls.list != 2 {
		t.Fatalf("minute 30, an event 25 minutes after the listing: %d lists, want each App's list at once", tick.calls.list)
	}
	if dirs := tick.bundles["implementer acme/widgets"].DirNames(); !slices.Contains(dirs, "umbrella") {
		t.Fatalf("the implementer bundle holds %q after the event, want the new installation's owner umbrella", dirs)
	}
}

func TestAnInstallationEventAtAListingsStartEndsItAtItsFiveMinutes(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tokens.HearInstallationEvents()
	r.tokens.InstallationChanged()
	listsAt(t, r, 0)
	if got := listsAt(t, r, 4); got != 0 {
		t.Fatalf("minute 4: %d lists, want none within the listing's five minutes", got)
	}
	if got := listsAt(t, r, 5); got != 2 {
		t.Fatalf("minute 5: %d lists, want each App's list again: an event at the listing's start may be missing from it", got)
	}
}

func TestStoppedInstallationEventsListEachAppEveryFiveMinutesAgain(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tokens.HearInstallationEvents()
	listsAt(t, r, 0)
	if got := listsAt(t, r, 10); got != 0 {
		t.Fatalf("minute 10 with the events heard: %d lists, want none", got)
	}
	r.tokens.InstallationEventsStopped()
	if got := listsAt(t, r, 11); got != 2 {
		t.Fatalf("minute 11 once the events stopped: %d lists, want each App's list again, the listing being 11 minutes old", got)
	}
	if got := listsAt(t, r, 15); got != 0 {
		t.Fatalf("minute 15: %d lists, want none within five minutes", got)
	}
	if got := listsAt(t, r, 16); got != 2 {
		t.Fatalf("minute 16: %d lists, want each App's list every five minutes as before", got)
	}
}

func TestAReconnectKeepsAListingFromBeforeItForItsFiveMinutesAlone(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	r.tokens.HearInstallationEvents()
	listsAt(t, r, 0)
	r.clock.set(3 * time.Minute)
	r.tokens.HearInstallationEvents()
	if got := listsAt(t, r, 4); got != 0 {
		t.Fatalf("minute 4: %d lists, want none within the listing's five minutes", got)
	}
	if got := listsAt(t, r, 5); got != 2 {
		t.Fatalf("minute 5: %d lists, want each App's list again: the listing is from before the reconnect at minute 3, whose events it may have missed", got)
	}
	if got := listsAt(t, r, 40); got != 0 {
		t.Fatalf("minute 40: %d lists, want none: the listing at minute 5 is from after the reconnect", got)
	}
}
