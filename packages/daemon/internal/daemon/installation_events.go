package daemon

import (
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/githubauthorityevents"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
)

const installationEventSettle = 3 * time.Second

type installationLists interface {
	HearInstallationEvents()
	InstallationEventsStopped()
	InstallationChanged()
}

type installationEvents struct {
	mu                  sync.Mutex
	subscribed, refused bool
}

func (w *workflowRuntime) installationLists() installationLists {
	lists, _ := w.tokens.(installationLists)
	return lists
}

func (w *workflowRuntime) installationEventOption() nats.Option {
	return func(o *nats.Options) error {
		reported, reconnected := o.AsyncErrorCB, o.ReconnectedCB
		o.AsyncErrorCB = func(conn *nats.Conn, sub *nats.Subscription, err error) {
			if subject := natsauth.RefusedSubscription(err); slices.Contains(listenerwire.GitHubInstallationSubjects(), subject) {
				w.installationEventsRefused()
			}
			if reported != nil {
				reported(conn, sub, err)
			}
		}
		o.ReconnectedCB = func(conn *nats.Conn) {
			w.installationEventsReconnected()
			if reconnected != nil {
				reconnected(conn)
			}
		}
		return nil
	}
}

func (w *workflowRuntime) watchInstallations(conn *nats.Conn) {
	if w.repositories == nil {
		return
	}
	for _, subject := range listenerwire.GitHubInstallationSubjects() {
		if _, err := conn.Subscribe(subject, w.installationEvent); err != nil {
			w.log.Warn("workflow: installation events unavailable; a repository GitHub answers a role App is not installed on is read again on the reread lane's timer, and each App's installation list lasts five minutes",
				"subject", subject, "error", err)
			w.installationEventsRefused()
			return
		}
	}
	w.installEvents.mu.Lock()
	defer w.installEvents.mu.Unlock()
	w.installEvents.subscribed = true
	if w.installEvents.refused {
		return
	}
	w.repositories.waitForInstallations(true)
	if lists := w.installationLists(); lists != nil {
		lists.HearInstallationEvents()
	}
	w.log.Info("workflow: the daemon hears GitHub's installation events, so a repository GitHub answers a role App is not installed on waits for one that names it, and each App's installation list lasts until one",
		"subjects", listenerwire.GitHubInstallationSubjects())
}

func (w *workflowRuntime) installationEventsRefused() {
	w.installEvents.mu.Lock()
	defer w.installEvents.mu.Unlock()
	if w.installEvents.refused {
		return
	}
	w.installEvents.refused = true
	if !w.installEvents.subscribed {
		return
	}
	if lists := w.installationLists(); lists != nil {
		lists.InstallationEventsStopped()
	}
	if ended := w.repositories.waitForInstallations(false); len(ended) != 0 {
		w.log.Info("workflow: NATS refused the installation events, so each repository that waited for one is read again on the reread lane's timer",
			"repositories", ended)
		wake(w.rereadWake)
	}
}

func (w *workflowRuntime) installationEventsReconnected() {
	w.installEvents.mu.Lock()
	defer w.installEvents.mu.Unlock()
	if !w.installEvents.subscribed || w.installEvents.refused {
		return
	}
	if lists := w.installationLists(); lists != nil {
		lists.HearInstallationEvents()
	}
	if woken := w.repositories.wakeAbsent(nil, "", w.refresherNow()); len(woken) != 0 {
		w.log.Info("workflow: NATS reconnected, so an installation event may have gone unheard; each repository that waits for one is read once more",
			"woken", woken)
		wake(w.rereadWake)
	}
}

func (w *workflowRuntime) installationEvent(msg *nats.Msg) {
	envelope, err := listenerwire.DecodeEnvelope(msg.Data)
	if err != nil || envelope.Source != "github" || envelope.Topic != msg.Subject {
		return
	}
	event, ok, err := githubauthorityevents.Decode(envelope)
	switch {
	case err != nil:
		w.log.Warn("workflow: an installation event's payload could not be read, so the daemon takes it to name every repository of every owner",
			"subject", msg.Subject, "delivery", envelope.SourceEventID, "error", err)
	case !ok || event.Kind != githubauthorityevents.KindInstallation && event.Kind != githubauthorityevents.KindInstallationRepositories:
		return
	}
	if lists := w.installationLists(); lists != nil {
		lists.InstallationChanged()
	}
	if err == nil && !event.Grants() {
		return
	}
	names := event.AddedRepositories
	if event.EveryRepository {
		names = nil
	}
	woken := w.repositories.wakeAbsent(names, event.Account, w.refresherNow())
	if len(woken) == 0 {
		return
	}
	w.log.Info("workflow: an installation event names repositories GitHub answered a role App is not installed on, so each is read once more",
		"kind", event.Kind, "action", event.Action, "delivery", envelope.SourceEventID, "account", event.Account, "woken", woken)
	wake(w.rereadWake)
}
