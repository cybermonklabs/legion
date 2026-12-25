package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const todaysGoldenPath = "testdata/todays-inputs.golden"

var todaysRows = []string{"1", "2", "2b", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "12b", "13", "14", "15", "16", "17", "18"}

type todaysDifference struct {
	golden, head string
}

var todaysNamedDifferences = map[string][]todaysDifference{
	"6": slices.Concat(
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7682 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 5),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 24),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7683 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7684 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7693 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7694 x}`}},
		slices.Repeat([]todaysDifference{{golden: `pass 1: error "copy role corpus-taken's message <the input> to its kept lane: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", next 0, finished false`, head: `pass 1: no error, next the next copy + 1, finished false`}}, 4),
		slices.Repeat([]todaysDifference{{golden: `pass 2: error "copy role corpus-taken's message <the input> to its kept lane: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes\nbus: the takeover record changed under this write: notifications.envoy.takeover.corpus-taken.ses_corpus_previous.<attempt> after 3: nats: wrong last sequence: 4", next 0, finished false`, head: `pass 2: no error, next the next copy + 1, finished false`}}, 4),
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}},
		slices.Repeat([]todaysDifference{{head: `kept notifications.envoy.kept.role.corpus-taken: event=<the next copy> source_event=source-event payload=""`}}, 4),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7651 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 5),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7652 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7653 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7662 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7663 x}`}},
		[]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7714 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=agent.takeover.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-taken sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-taken ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7715 x}`}},
		slices.Repeat([]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7716 x}`}}, 2),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7719 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7720 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-taken sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-taken ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7717 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7718 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7727 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7728 x}`}},
	),
	"7": slices.Concat(
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7682 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 5),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 48),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 24),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7683 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7684 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7693 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7694 x}`}},
		slices.Repeat([]todaysDifference{{golden: `pass 1: error "copy role corpus-taken's message <the input> to its kept lane: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", next 0, finished false`, head: `pass 1: no error, next the next copy + 1, finished false`}}, 4),
		slices.Repeat([]todaysDifference{{golden: `pass 2: error "copy role corpus-taken's message <the input> to its kept lane: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes\nbus: the takeover record changed under this write: notifications.envoy.takeover.corpus-taken.ses_corpus_previous.handover-ses_corpus_holder after 3: nats: wrong last sequence: 4", next 0, finished false`, head: `pass 2: no error, next the next copy + 1, finished false`}}, 4),
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}},
		slices.Repeat([]todaysDifference{{head: `kept notifications.envoy.kept.role.corpus-taken: event=<the next copy> source_event=source-event payload=""`}}, 4),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7651 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 5),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7652 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7653 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7662 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7663 x}`}},
		[]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-taken.1 summary="Envoy dropped your message to role corpus-taken: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-taken.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7714 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=agent.takeover.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-taken sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-taken ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7715 x}`}},
		slices.Repeat([]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7716 x}`}}, 2),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7719 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7720 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-taken sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-taken ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7717 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7718 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7727 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-taken: event=<the input> source_event=source-event payload={7728 x}`}},
		slices.Repeat([]todaysDifference{{golden: `pass 1: error "hand ses_corpus_previous's message <the input> over to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", next 0, finished false`, head: `pass 1: no error, next the next copy + 1, finished false`}}, 16),
		slices.Repeat([]todaysDifference{{golden: `pass 2: error "hand ses_corpus_previous's message <the input> over to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes\nbus: the takeover record changed under this write: notifications.envoy.takeover.corpus-handed.ses_corpus_previous.handover-ses_corpus_holder after 3: nats: wrong last sequence: 4", next 0, finished false`, head: `pass 2: no error, next the next copy + 1, finished false`}}, 16),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.session.ses_corpus_previous.1 summary="Envoy dropped your message to session ses_corpus_previous: it is too large for the message bus." payload="Envoy dropped a message that you sent to session ses_corpus_previous.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the next copy" payload=""`}}, 4),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload={7732 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.session.ses_corpus_previous.1 summary="Envoy dropped your message to session ses_corpus_previous: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you sent to session ses_corpus_previous.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload={7733 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.session.ses_corpus_previous.1 summary="Envoy dropped your message to session ses_corpus_previous: it is too large for the message bus." payload="Envoy dropped a message that you sent to session ses_corpus_previous.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the next copy" payload=""`}}, 4),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload={7728 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.session.ses_corpus_previous.1 summary="Envoy dropped your message to session ses_corpus_previous: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you sent to session ses_corpus_previous.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload={7729 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.agent.ses_corpus_holder key=agent.takeover.<id> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=dispatch-<the input key> delivery_status=failed event_id=<the input> machine_id=test sequence=1 session_id= source_event_id=source-event source_session= target_session=ses_corpus_previous topic=notifications.agent.ses_corpus_previous ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.agent.ses_corpus_holder key=agent.takeover.<id> summary="the input" payload={7759 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.agent.ses_corpus_holder key=agent.takeover.<id> summary="the input" payload={7760 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<the input key> delivery_status=failed event_id=<the input> machine_id=test sequence=1 session_id= source_event_id=source-event source_session= target_session=ses_corpus_previous topic=notifications.agent.ses_corpus_previous ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload={7766 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload={7767 x}`}},
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="the input" payload=""`}},
		[]todaysDifference{{head: `kept notifications.envoy.kept.role.corpus-handed: event=<the role copy on the project form> source_event=source-event payload=""`}},
	),
	"8": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener role forward failed" delivery_status=failed error=too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes event_id=<the input> machine_id=test session_id=ses_corpus_holder topic=notifications.role.corpus-forward ts=<time>`}}, 16),
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener exception publish failed" error=publish delivery exception: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes machine_id=test topic=notifications.role.corpus-forward ts=<time>`}}, 16),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-forward.<id> summary="Envoy dropped your message to role corpus-forward: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-forward.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-forward key=envoy.role.forward.publish.<the input key> summary="the input" payload={7667 x}`}},
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="delivered"} 2`, head: `counter test_messages_delivered{delivery_status="delivered"} 1`}}, 8),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-forward.<id> summary="Envoy dropped your message to role corpus-forward: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-forward.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 8),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-forward key=envoy.role.forward.publish.<the input key> summary="the input" payload={7668 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.legion-daemon:EXAMPLE: event=<id> source=envoy source_event=<the input> topic=notifications.agent.legion-daemon:EXAMPLE key=envoy.dead-letter.corpus-forward.<id> summary="Envoy dropped your message to role corpus-forward: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-forward.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-forward key=envoy.role.forward.publish.<the input key> summary="the input" payload={7663 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.legion-daemon:EXAMPLE: event=<id> source=envoy source_event=<the input> topic=notifications.agent.legion-daemon:EXAMPLE key=envoy.dead-letter.corpus-forward.<id> summary="Envoy dropped your message to role corpus-forward: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-forward.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-forward key=envoy.role.forward.publish.<the input key> summary="the input" payload={7664 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=dispatch-<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-forward sequence=0 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-forward ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-forward key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7699 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-forward key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7700 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-forward sequence=0 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-forward ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-forward key=envoy.role.forward.publish.<the input key> summary="the input" payload={7701 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-forward key=envoy.role.forward.publish.<the input key> summary="the input" payload={7702 x}`}},
	),
	"9": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener kept role message publish failed" error=keep the role corpus-keep message on its kept lane under publish.<the input key>:notifications.envoy.kept.role.corpus-keep: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes event_id=<the input> machine_id=test role=corpus-keep ts=<time>`}}, 12),
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener exception publish failed" error=publish delivery exception: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes machine_id=test topic=notifications.role.corpus-keep ts=<time>`}}, 16),
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="skipped"} 1`}}, 16),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-keep.<id> summary="Envoy dropped your message to role corpus-keep: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-keep.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 24),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7736 x}`}},
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="kept"} 2`, head: `counter test_messages_delivered{delivery_status="kept"} 1`}}, 8),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-keep.<id> summary="Envoy dropped your message to role corpus-keep: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-keep.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7737 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.legion-daemon:EXAMPLE: event=<id> source=envoy source_event=<the input> topic=notifications.agent.legion-daemon:EXAMPLE key=envoy.dead-letter.corpus-keep.<id> summary="Envoy dropped your message to role corpus-keep: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-keep.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7732 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.legion-daemon:EXAMPLE: event=<id> source=envoy source_event=<the input> topic=notifications.agent.legion-daemon:EXAMPLE key=envoy.dead-letter.corpus-keep.<id> summary="Envoy dropped your message to role corpus-keep: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-keep.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7733 x}`}},
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener kept role message publish failed" error=keep the role corpus-keep message on its kept lane under dispatch-<the input key>:notifications.envoy.kept.role.corpus-keep: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes event_id=<the input> machine_id=test role=corpus-keep ts=<time>`}}, 4),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=dispatch-<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-keep sequence=0 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-keep ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7768 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7769 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-keep sequence=0 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-keep ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7770 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-keep: event=<the input> source_event=source-event payload={7771 x}`}},
	),
	"10": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener role forward failed" delivery_status=failed error=too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes event_id=<the input> machine_id=test session_id=ses_corpus_holder topic=notifications.role.corpus-refresh ts=<time>`}}, 16),
		slices.Repeat([]todaysDifference{{golden: `ERROR "listener exception publish failed" error=publish delivery exception: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes machine_id=test topic=notifications.role.corpus-refresh ts=<time>`}}, 16),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-refresh.<id> summary="Envoy dropped your message to role corpus-refresh: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-refresh.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-refresh key=envoy.role.forward.publish.<the input key> summary="the input" payload={7667 x}`}},
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="delivered"} 1`}}, 8),
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="failed"} 1`, head: `counter test_messages_delivered{delivery_status="failed"} 2`}}, 8),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-refresh.<id> summary="Envoy dropped your message to role corpus-refresh: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-refresh.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-refresh key=envoy.role.forward.publish.<the input key> summary="the input" payload={7668 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.legion-daemon:EXAMPLE: event=<id> source=envoy source_event=<the input> topic=notifications.agent.legion-daemon:EXAMPLE key=envoy.dead-letter.corpus-refresh.<id> summary="Envoy dropped your message to role corpus-refresh: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-refresh.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-refresh key=envoy.role.forward.publish.<the input key> summary="the input" payload={7663 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.legion-daemon:EXAMPLE: event=<id> source=envoy source_event=<the input> topic=notifications.agent.legion-daemon:EXAMPLE key=envoy.dead-letter.corpus-refresh.<id> summary="Envoy dropped your message to role corpus-refresh: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-refresh.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-refresh key=envoy.role.forward.publish.<the input key> summary="the input" payload={7664 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=dispatch-<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-refresh sequence=0 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-refresh ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-refresh key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7699 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-refresh key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7700 x}`}},
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-refresh sequence=0 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-refresh ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-refresh key=envoy.role.forward.publish.<the input key> summary="the input" payload={7701 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-refresh key=envoy.role.forward.publish.<the input key> summary="the input" payload={7702 x}`}},
	),
	"11": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `the input: status 202, outcome accepted, kept=true kept_reason=unclaimed`, head: `the input: status 413, outcome too_large, error=keep the role corpus-route message on its kept lane under publish.<uuid>:notifications.envoy.kept.role.corpus-route: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes, which only its Envoy-Origin-Subject header takes past that payload: without the header it takes <n> bytes`}}, 8),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-route: event=<the input> source_event=<id> payload={7457 x}`}},
		slices.Repeat([]todaysDifference{{golden: `stored notifications.legion.wake: event=<id> source=envoy source_event=<id> topic=notifications.legion.wake key=legion.wake.<id> summary="legion wake: role_message corpus-route" payload="{\"kind\":\"role_message\",\"role\":\"corpus-route\",\"at\":<ms>,\"kept\":true}"`, head: `stored notifications.legion.wake: event=<id> source=envoy source_event=<id> topic=notifications.legion.wake key=legion.wake.<id> summary="legion wake: role_message corpus-route" payload="{\"kind\":\"role_message\",\"role\":\"corpus-route\",\"at\":<ms>}"`}}, 8),
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="kept"} 3`, head: `counter test_messages_delivered{delivery_status="kept"} 2`}}, 8),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener kept role message publish failed" error=keep the role corpus-route message on its kept lane under publish.<uuid>:notifications.envoy.kept.role.corpus-route: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes, which only its Envoy-Origin-Subject header takes past that payload: without the header it takes <n> bytes event_id=<id> machine_id=test role=corpus-route ts=<time>`}}, 8),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 8),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-route: event=<the input> source_event=<id> payload={7458 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-route: event=<the input> source_event=<id> payload={7501 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-route: event=<the input> source_event=<id> payload={7502 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-route: event=<the input> source_event=dispatch-post:message:<uuid> payload={7561 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-route: event=<the input> source_event=dispatch-post:message:<uuid> payload={7562 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.for.120.role.corpus-route: event=<the input> source_event=dispatch-post:message:<uuid> payload={7475 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.for.120.role.corpus-route: event=<the input> source_event=dispatch-post:message:<uuid> payload={7476 x}`}},
	),
	"12": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `the input: status 202, outcome accepted, holder=ses_corpus_holder kept=true recipient=ses_corpus_target`, head: `the input: status 413, outcome too_large, error=the kept lane of role corpus-send-role did not store the message: keep the role corpus-send-role message on its kept lane under agent.ses_corpus_target.<uuid>:notifications.envoy.kept.role.corpus-send-role: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes, which only its Envoy-Origin-Subject header takes past that payload: without the header it takes <n> bytes`}}, 4),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-send-role: event=<the input> source_event=<id> payload={7519 x}`}},
		slices.Repeat([]todaysDifference{{golden: `stored notifications.legion.wake: event=<id> source=envoy source_event=<id> topic=notifications.legion.wake key=legion.wake.<id> summary="legion wake: role_message corpus-send-role" payload="{\"kind\":\"role_message\",\"role\":\"corpus-send-role\",\"at\":<ms>,\"kept\":true}"`, head: `stored notifications.legion.wake: event=<id> source=envoy source_event=<id> topic=notifications.legion.wake key=legion.wake.<id> summary="legion wake: role_message corpus-send-role" payload="{\"kind\":\"role_message\",\"role\":\"corpus-send-role\",\"at\":<ms>}"`}}, 6),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener kept role message publish failed" error=keep the role corpus-send-role message on its kept lane under agent.ses_corpus_target.<uuid>:notifications.envoy.kept.role.corpus-send-role: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes, which only its Envoy-Origin-Subject header takes past that payload: without the header it takes <n> bytes event_id=<id> machine_id=test role=corpus-send-role ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-send-role: event=<the input> source_event=<id> payload={7520 x}`}},
		slices.Repeat([]todaysDifference{{golden: `kept notifications.envoy.kept.for.120.role.corpus-send-role: event=<the input> source_event=<id> payload={7417 x}`}}, 2),
		slices.Repeat([]todaysDifference{{golden: `kept notifications.envoy.kept.for.120.role.corpus-send-role: event=<the input> source_event=<id> payload={7418 x}`}}, 2),
		slices.Repeat([]todaysDifference{{golden: `the input: status 202, outcome accepted, kept=true recipient=ses_corpus_target`, head: `the input: status 413, outcome too_large, error=the kept lane of role corpus-send-role did not store the message: keep the role corpus-send-role message on its kept lane under agent.ses_corpus_target.<uuid>:notifications.envoy.kept.role.corpus-send-role: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes, which only its Envoy-Origin-Subject header takes past that payload: without the header it takes <n> bytes`}}, 2),
	),
	"13": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `walk 1: error "forward role corpus-late's kept message <the input> to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 2, ended 0`, head: `walk 1: no error, end 0, forwarded 2, ended 0`}}, 20),
		slices.Repeat([]todaysDifference{{golden: `walk 2: error "forward role corpus-late's kept message <the input> to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 0`, head: `walk 2: no error, end 0, forwarded 0, ended 0`}}, 20),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7670 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-late.1 summary="Envoy dropped your message to role corpus-late: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-late.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 5),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}}, 6),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 24),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7671 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7672 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7695 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7696 x}`}},
		slices.Repeat([]todaysDifference{{golden: `walk 1: error "forward role corpus-late's kept message <the input> to ses_corpus_holder: whether a frame stands was not settled: copy role corpus-late's message <the input> to its kept lane: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 0`, head: `walk 1: no error, end 0, forwarded 2, ended 0`}}, 4),
		slices.Repeat([]todaysDifference{{golden: `walk 2: error "forward role corpus-late's kept message <the input> to ses_corpus_holder: whether a frame stands was not settled: copy role corpus-late's message <the input> to its kept lane: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 0`, head: `walk 2: no error, end 0, forwarded 0, ended 0`}}, 4),
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-late.1 summary="Envoy dropped your message to role corpus-late: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-late.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}},
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}},
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="delivered"} 2`}}, 4),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7639 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-late.1 summary="Envoy dropped your message to role corpus-late: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-late.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 5),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7640 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7641 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7664 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7665 x}`}},
		[]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-late.1 summary="Envoy dropped your message to role corpus-late: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-late.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}},
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7702 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the input key> summary="the input" payload=""`}}, 6),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=agent.takeover.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-late sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-late ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7703 x}`}},
		slices.Repeat([]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7704 x}`}}, 2),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7721 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7722 x}`}},
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the next copy key> summary="the next copy" payload=""`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}}, 6),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-late sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-late ts=<time>`}}, 6),
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7705 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7706 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7729 x}`}},
		[]todaysDifference{{golden: `kept notifications.envoy.kept.role.corpus-late: event=<the input> source_event=source-event payload={7730 x}`}},
		[]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}},
	),
	"14": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `walk 1: error "forward role corpus-drain's kept message <the input> to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 0`, head: `walk 1: no error, end 0, forwarded 1, ended 1`}}, 16),
		slices.Repeat([]todaysDifference{{golden: `walk 2: error "forward role corpus-drain's kept message <the input> to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 0`, head: `walk 2: no error, end 0, forwarded 0, ended 0`}}, 16),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-drain.1 summary="Envoy dropped your message to role corpus-drain: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-drain.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="delivered"} 1`}}, 16),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 24),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		slices.Repeat([]todaysDifference{{golden: `walk 1: no error, end 0, forwarded 2, ended 0`, head: `walk 1: no error, end 0, forwarded 1, ended 1`}}, 8),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the input key> summary="the input" payload={7612 x}`}},
		slices.Repeat([]todaysDifference{{golden: `counter test_messages_delivered{delivery_status="delivered"} 2`, head: `counter test_messages_delivered{delivery_status="delivered"} 1`}}, 8),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-drain.1 summary="Envoy dropped your message to role corpus-drain: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-drain.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the input key> summary="the input" payload={7613 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-drain.1 summary="Envoy dropped your message to role corpus-drain: it is too large for the message bus." payload="Envoy dropped a message that you published to role corpus-drain.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because it is larger than the message bus takes.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}}, 4),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the input key> summary="the input" payload={7350 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-drain.1 summary="Envoy dropped your message to role corpus-drain: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-drain.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 2),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the input key> summary="the input" payload={7351 x}`}},
		slices.Repeat([]todaysDifference{{head: `expiry notice notifications.envoy.kept.expired.corpus-drain: {"event_id":"<the input>","source_event_id":"source-event","role":"corpus-drain","attempt":1,"dedupe_key":"dispatch-<the input key>","sequence":1,"kept_at":<ms>,"dropped_at":<ms>}`}}, 6),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.role.corpus-drain key=envoy.role.forward.dispatch-<the next copy key> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `counter test_role_kept_expiry_notices{result="stored"} 1`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-drain key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7644 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-drain key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7645 x}`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<the input key> delivery_status=failed event_id=<the input> machine_id=test role=corpus-drain sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-drain ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the input key> summary="the input" payload={7646 x}`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-drain key=envoy.role.forward.publish.<the input key> summary="the input" payload={7647 x}`}},
	),
	"15": slices.Concat(
		slices.Repeat([]todaysDifference{{golden: `walk 1: error "forward role corpus-late's kept message <the input> to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 1`, head: `walk 1: no error, end 0, forwarded 2, ended 1`}}, 16),
		slices.Repeat([]todaysDifference{{golden: `walk 2: error "forward role corpus-late's kept message <the input> to ses_corpus_holder: too large to publish whole: a message of <n> bytes, its headers included, against the server's max payload of <n> bytes", end 5, forwarded 0, ended 0`, head: `walk 2: no error, end 0, forwarded 0, ended 0`}}, 16),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_sender: event=<id> source=envoy source_event=<the input> topic=notifications.agent.ses_corpus_sender key=envoy.dead-letter.corpus-late.1 summary="Envoy dropped your message to role corpus-late: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-late.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 6),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="delivered"} 2`}}, 16),
		slices.Repeat([]todaysDifference{{head: `counter test_messages_delivered{delivery_status="failed"} 1`}}, 24),
		slices.Repeat([]todaysDifference{{head: `counter test_role_dead_letters{result="stored"} 1`}}, 12),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload={7653 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload={7654 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.legion.EXAMPLE.reports: event=<id> source=envoy source_event=<the input> topic=notifications.legion.EXAMPLE.reports key=envoy.dead-letter.corpus-late.1 summary="Envoy dropped your message to role corpus-late: the header that names the subject it was first published on makes it too large for the message bus." payload="Envoy dropped a message that you published to role corpus-late.\nThe event ID of the message is <the input>.\nThe first line of the message is: the input\nEnvoy kept the message at <time>. Envoy dropped the message at <time>.\nEnvoy could not send this copy because its Envoy-Origin-Subject header, which names the subject the message was first published on, makes it larger than the message bus takes. Without that header the copy fits.\nThe key of the message is <the input key>. If you send the message again with the same key, Envoy can answer as it answered the first send, and possibly no session gets the message. To send the message again, send it as a new message with a new key."`}}, 6),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}}, 4),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload={7622 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload={7623 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=agent source_event=source-event source_session=legion-daemon:EXAMPLE topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the input key> summary="the input" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the next copy key> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=agent.takeover.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-late sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-late ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7685 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the input key> summary="the input" payload=""`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the input key> summary="the input" payload={7686 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.dispatch-<the input key> summary="the input" payload=""`}},
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `stored notifications.agent.ses_corpus_holder: event=<the next copy> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the next copy key> summary="the next copy" payload=""`}}, 4),
		slices.Repeat([]todaysDifference{{head: `ERROR "listener ended a kept role message it cannot forward" dedupe_key=publish.<id> delivery_status=failed event_id=<the input> machine_id=test role=corpus-late sequence=1 session_id= source_event_id=source-event source_session= topic=notifications.role.corpus-late ts=<time>`}}, 6),
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload={7687 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}},
		[]todaysDifference{{golden: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload={7688 x}`, head: `stored notifications.agent.ses_corpus_holder: event=<the input> source=dispatch source_event=source-event topic=notifications.role.corpus-late key=envoy.role.forward.publish.<the input key> summary="the input" payload=""`}},
	),
	"17": {
		{head: `stored notifications.agent.ses_corpus_holder: event=<a direct message on a project agent subject> source=agent source_event=source-event source_session=ses_corpus_sender topic=notifications.agent.ses_corpus_holder key=publish.<id> summary="a direct message on a project agent subject" payload=""`},
	},
}

var todaysGolden struct {
	mu       sync.Mutex
	read     bool
	base     string
	sections map[string][]string
	err      error
}

func readTodaysGolden() (string, map[string][]string, error) {
	data, err := os.ReadFile(todaysGoldenPath)
	if err != nil {
		return "", nil, err
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<22)
	sections := map[string][]string{}
	var base, row string
	for first := true; scanner.Scan(); first = false {
		line := scanner.Text()
		if first {
			base = line
			continue
		}
		if name, ok := strings.CutPrefix(line, "== row "); ok {
			row = name
			sections[row] = []string{}
			continue
		}
		if row == "" {
			return "", nil, fmt.Errorf("%s holds the line %q before any row", todaysGoldenPath, line)
		}
		sections[row] = append(sections[row], line)
	}
	return base, sections, scanner.Err()
}

func writeTodaysGolden(t *testing.T, row string, lines []string) {
	t.Helper()
	todaysGolden.mu.Lock()
	defer todaysGolden.mu.Unlock()
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("read the commit the golden is made at (git rev-parse HEAD): %v; -update runs in a git checkout of the merge base", err)
	}
	_, sections, err := readTodaysGolden()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		sections = map[string][]string{}
	case err != nil:
		t.Fatalf("read %s: %v", todaysGoldenPath, err)
	}
	sections[row] = lines
	var out strings.Builder
	fmt.Fprintf(&out, "base %s\n", strings.TrimSpace(string(head)))
	for _, name := range todaysRows {
		held, ok := sections[name]
		if !ok {
			continue
		}
		out.WriteString("== row " + name + "\n")
		for _, line := range held {
			out.WriteString(line + "\n")
		}
	}
	if err := os.WriteFile(todaysGoldenPath, []byte(out.String()), 0o644); err != nil {
		t.Fatalf("write %s: %v", todaysGoldenPath, err)
	}
}

func todaysGoldenRow(t *testing.T, row string) (string, []string) {
	t.Helper()
	todaysGolden.mu.Lock()
	defer todaysGolden.mu.Unlock()
	if !todaysGolden.read {
		todaysGolden.base, todaysGolden.sections, todaysGolden.err = readTodaysGolden()
		todaysGolden.read = true
	}
	if todaysGolden.err != nil {
		t.Fatalf("read %s: %v", todaysGoldenPath, todaysGolden.err)
	}
	lines, ok := todaysGolden.sections[row]
	if !ok {
		t.Fatalf("%s holds no transcript of row %s; make it at the merge base with -update", todaysGoldenPath, row)
	}
	return todaysGolden.base, lines
}

type todaysOp struct {
	kind byte
	line string
}

func todaysDiff(want, got []string, named []todaysDifference) []string {
	lcs := make([][]int, len(want)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(got)+1)
	}
	for i := len(want) - 1; i >= 0; i-- {
		for j := len(got) - 1; j >= 0; j-- {
			if want[i] == got[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []todaysOp
	i, j := 0, 0
	for i < len(want) || j < len(got) {
		switch {
		case i < len(want) && j < len(got) && want[i] == got[j]:
			ops = append(ops, todaysOp{' ', want[i]})
			i, j = i+1, j+1
		case j < len(got) && (i == len(want) || lcs[i][j+1] >= lcs[i+1][j]):
			ops = append(ops, todaysOp{'+', got[j]})
			j++
		default:
			ops = append(ops, todaysOp{'-', want[i]})
			i++
		}
	}
	for _, difference := range named {
		removed := slices.IndexFunc(ops, func(op todaysOp) bool { return op.kind == '-' && op.line == difference.golden })
		added := slices.IndexFunc(ops, func(op todaysOp) bool { return op.kind == '+' && op.line == difference.head })
		switch {
		case difference.golden == "" && added >= 0:
			ops[added].kind = 'n'
		case difference.head == "" && removed >= 0:
			ops[removed].kind = 'n'
		case removed >= 0 && added >= 0:
			ops[removed].kind, ops[added].kind = 'n', 'n'
		}
	}
	var out []string
	context := ""
	for _, op := range ops {
		if op.kind == ' ' && strings.HasPrefix(op.line, "input ") {
			context = op.line
		}
		if op.kind != '-' && op.kind != '+' {
			continue
		}
		if context != "" {
			out = append(out, "  "+context)
			context = ""
		}
		out = append(out, string(op.kind)+" "+op.line)
	}
	return out
}

type todaysTranscript struct {
	row    string
	mu     sync.Mutex
	inputs map[int][]string
	labels map[string]string
}

func newTodaysTranscript(row string) *todaysTranscript {
	return &todaysTranscript{row: row, inputs: map[int][]string{}, labels: map[string]string{}}
}

func (tr *todaysTranscript) lines() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var lines []string
	for _, at := range slices.Sorted(maps.Keys(tr.inputs)) {
		lines = append(lines, tr.inputs[at]...)
	}
	return lines
}

func (tr *todaysTranscript) check(t *testing.T) {
	t.Helper()
	got := tr.lines()
	if t.Failed() {
		t.Logf("row %s's transcript so far:\n%s", tr.row, strings.Join(got, "\n"))
		return
	}
	if *update {
		writeTodaysGolden(t, tr.row, got)
		return
	}
	base, want := todaysGoldenRow(t, tr.row)
	if diff := todaysDiff(want, got, todaysNamedDifferences[tr.row]); len(diff) > 0 {
		t.Errorf("row %s's transcript differs from the one %s holds (%s), beyond its named differences (- the golden's, + this tree's):\n%s",
			tr.row, todaysGoldenPath, base, strings.Join(diff, "\n"))
	}
}

type todaysInput struct {
	tr   *todaysTranscript
	at   int
	name string
}

func (tr *todaysTranscript) input(at int, name string) *todaysInput {
	in := &todaysInput{tr: tr, at: at, name: name}
	in.add("input %s", name)
	return in
}

func (in *todaysInput) add(format string, args ...any) {
	line := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", `\n`)
	in.tr.mu.Lock()
	defer in.tr.mu.Unlock()
	in.tr.inputs[in.at] = append(in.tr.inputs[in.at], line)
}

func todaysID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:16])
}

func (in *todaysInput) id(label string) string {
	id := todaysID(in.tr.row + "\x00" + in.name + "\x00" + label)
	in.tr.mu.Lock()
	defer in.tr.mu.Unlock()
	in.tr.labels[id] = label
	return id
}

func (in *todaysInput) label(id, label string) {
	in.tr.mu.Lock()
	defer in.tr.mu.Unlock()
	in.tr.labels[id] = label
}

var (
	todaysTimes  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	todaysMillis = regexp.MustCompile(`\b1\d{12}\b`)
	todaysCounts = regexp.MustCompile(`\d+ bytes`)
	todaysHexIDs = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	todaysUUIDs  = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	todaysNUIDs  = regexp.MustCompile(`\b[0-9A-Za-z]{22}\b`)
)

func (in *todaysInput) text(s string) string {
	in.tr.mu.Lock()
	labels := maps.Clone(in.tr.labels)
	in.tr.mu.Unlock()
	s = todaysTimes.ReplaceAllString(s, "<time>")
	s = todaysMillis.ReplaceAllString(s, "<ms>")
	s = todaysCounts.ReplaceAllString(s, "<n> bytes")
	s = todaysHexIDs.ReplaceAllStringFunc(s, func(id string) string {
		if label, ok := labels[id]; ok {
			return "<" + label + ">"
		}
		return "<id>"
	})
	s = todaysUUIDs.ReplaceAllString(s, "<uuid>")
	return todaysNUIDs.ReplaceAllString(s, "<nuid>")
}

func (in *todaysInput) ref(id string) string {
	if id == "" {
		return "-"
	}
	return in.text(id)
}

func todaysPadding(payload string) bool {
	return len(payload) > 0 && strings.Trim(payload, "x") == ""
}

func (in *todaysInput) payload(payload string) string {
	var notice relayTooLargePayload
	if strings.HasPrefix(payload, "{") && json.Unmarshal([]byte(payload), &notice) == nil && notice.Reason != "" {
		return fmt.Sprintf("notice{reason=%s event=%s topic=%s}", notice.Reason, in.ref(notice.EventID), notice.OriginalTopic)
	}
	if todaysPadding(payload) {
		return fmt.Sprintf("{%d x}", len(payload))
	}
	return strconv.Quote(in.text(payload))
}

func (in *todaysInput) envelopeText(item contracts.Envelope) string {
	fields := []string{"event=" + in.ref(item.EventID), "source=" + item.Source}
	if item.SourceEventID != "" {
		fields = append(fields, "source_event="+in.ref(item.SourceEventID))
	}
	if item.SourceSession != "" {
		fields = append(fields, "source_session="+item.SourceSession)
	}
	fields = append(fields, "topic="+item.Topic)
	if item.Role != "" {
		fields = append(fields, "role="+item.Role)
	}
	fields = append(fields, "key="+in.text(item.DedupeKey), "summary="+in.summary(item.PayloadSummary), "payload="+in.payload(item.Payload))
	return strings.Join(fields, " ")
}

func (in *todaysInput) summary(summary string) string {
	if cut := strings.TrimSuffix(summary, "…"); todaysPadding(cut) {
		return fmt.Sprintf("{%d x}%s", len(cut), summary[len(cut):])
	}
	return strconv.Quote(in.text(summary))
}

func (in *todaysInput) envelope(what, subject string, data []byte) {
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		in.add("%s %s: no envelope (%d bytes)", what, subject, len(data))
		return
	}
	in.add("%s %s: %s", what, subject, in.envelopeText(item))
}

func todaysBookkeeping(subject string) bool {
	return strings.HasPrefix(subject, bus.TakeoverSubjectPrefix) || strings.HasPrefix(subject, bus.SessionResumeSubjectPrefix) ||
		(strings.HasPrefix(subject, bus.KeptTopicPrefix) && strings.Contains(subject, "cursor."))
}

func (in *todaysInput) stream(t *testing.T, client *bus.Client, from uint64) {
	t.Helper()
	stored, err := readStoredFrom(testwait.Context(t), client, ">", from)
	if err != nil {
		t.Fatalf("read the stream from %d: %v", from, err)
	}
	var wakes []string
	for _, message := range stored {
		subject := message.Subject
		switch {
		case todaysBookkeeping(subject):
		case subject == bus.LegionWakeTopic:
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				wakes = append(wakes, "stored "+subject+": no envelope")
				continue
			}
			wakes = append(wakes, "stored "+subject+": "+in.envelopeText(item))
		case strings.HasPrefix(subject, bus.KeptExpiredSubjectPrefix):
			in.add("expiry notice %s: %s", subject, in.text(string(message.Data)))
		case strings.HasPrefix(subject, bus.KeptTopicPrefix):
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				in.add("kept %s: no envelope", subject)
				continue
			}
			in.add("kept %s: event=%s source_event=%s payload=%s", subject, in.ref(item.EventID), in.ref(item.SourceEventID), in.payload(item.Payload))
		case strings.HasPrefix(subject, "notifications.legion.") && strings.Contains(subject, ".agents."):
			in.handoff(subject, message.Data)
		default:
			in.envelope("stored", subject, message.Data)
		}
	}
	slices.Sort(wakes)
	for _, wake := range wakes {
		in.add("%s", wake)
	}
}

func (in *todaysInput) handoff(subject string, data []byte) {
	var handoff struct {
		OriginalTopic string          `json:"original_topic"`
		TargetSession string          `json:"target_session"`
		RoleToken     string          `json:"role_token"`
		Project       string          `json:"project"`
		Envelope      json.RawMessage `json:"envelope"`
	}
	var item contracts.Envelope
	if json.Unmarshal(data, &handoff) != nil || json.Unmarshal(handoff.Envelope, &item) != nil {
		in.add("hand-off %s: undecodable (%d bytes)", subject, len(data))
		return
	}
	in.add("hand-off %s: target=%s role_token=%s project=%s original_topic=%s %s", subject, handoff.TargetSession, handoff.RoleToken,
		handoff.Project, handoff.OriginalTopic, in.envelopeText(item))
}

func (in *todaysInput) errorLines(logs string) {
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["level"] != "ERROR" {
			continue
		}
		var fields []string
		for _, key := range slices.Sorted(maps.Keys(record)) {
			switch key {
			case "time", "level", "msg", "reason", "kind", "trace_id":
				continue
			}
			fields = append(fields, key+"="+in.text(fmt.Sprint(record[key])))
		}
		in.add("ERROR %q %s", record["msg"], strings.Join(fields, " "))
	}
}

var todaysSeries = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(.*)\})? (\S+)$`)

var todaysLabel = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)

func (in *todaysInput) counters(t *testing.T, met *metrics.Registry, prefixes []string, drop ...string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	sums := map[string]float64{}
	for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
		match := todaysSeries.FindStringSubmatch(line)
		if match == nil || !slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(match[1], prefix) }) {
			continue
		}
		name := match[1]
		if strings.HasSuffix(name, "_bucket") || strings.HasSuffix(name, "_sum") || strings.HasSuffix(name, "_count") || strings.Contains(name, "duration") || strings.HasSuffix(name, "_seconds") {
			continue
		}
		var labels []string
		for _, label := range todaysLabel.FindAllStringSubmatch(match[3], -1) {
			if !slices.Contains(drop, label[1]) {
				labels = append(labels, label[1]+"="+strconv.Quote(label[2]))
			}
		}
		slices.Sort(labels)
		value, err := strconv.ParseFloat(match[4], 64)
		if err != nil {
			t.Fatalf("the metrics line %q carries no value: %v", line, err)
		}
		sums[name+"{"+strings.Join(labels, ",")+"}"] += value
	}
	for _, series := range slices.Sorted(maps.Keys(sums)) {
		if sums[series] != 0 {
			in.add("counter %s %v", series, sums[series])
		}
	}
}

const todaysCap = 8 << 10

const (
	todaysSender = "ses_corpus_sender"
	todaysHolder = "ses_corpus_holder"
)

type todaysSize struct {
	name string
	path bool
	off  int
}

var todaysSizes = []todaysSize{
	{"the max minus 1", false, -1},
	{"the max", false, 0},
	{"the max plus 1", false, 1},
	{"the max minus 1 with the path's bytes", true, -1},
	{"the max with the path's bytes", true, 0},
	{"the max plus 1 with the path's bytes", true, 1},
}

var todaysKinds = []string{"session", "daemon", "dispatch", "unanswered"}

func (in *todaysInput) copyOf(kind, topic, label string) contracts.Envelope {
	item := contracts.Envelope{
		EventID:        in.id(label),
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      bus.PublishDedupePrefix + in.id(label+" key"),
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: label,
		TraceID:        in.id(label + " trace"),
	}
	switch kind {
	case "session":
		item.SourceSession = todaysSender
	case "daemon":
		item.SourceSession = receiptDaemon
	case "dispatch":
		item.Source, item.DedupeKey = "dispatch", "dispatch-"+in.id(label+" key")
	case "unanswered":
		item.Source = "dispatch"
	}
	return item
}

func todaysKeep(kind string) bus.Keep {
	return bus.Keep{Receipts: kind == "daemon"}
}

func todaysHeader(kind, msgID string) natsgo.Header {
	header := natsgo.Header{}
	if msgID != "" {
		header.Set(natsgo.MsgIdHdr, msgID)
	}
	if kind == "daemon" {
		header.Set(bus.KeptReceiptsHeader, "true")
	}
	return header
}

func todaysBytes(header natsgo.Header, data []byte) int {
	return bus.MessageBytes(&natsgo.Msg{Header: header, Data: data})
}

func sized(t *testing.T, item contracts.Envelope, target int, bytesOf func(contracts.Envelope) int) contracts.Envelope {
	t.Helper()
	item.Payload = "x"
	fixed := bytesOf(item) - 1
	if target <= fixed {
		t.Fatalf("UNKNOWN: an input of %d bytes is no larger than its fixed fields, %d bytes", target, fixed)
	}
	item.Payload = strings.Repeat("x", target-fixed)
	if got := bytesOf(item); got != target {
		t.Fatalf("UNKNOWN: the padded input takes %d bytes, want %d", got, target)
	}
	return item
}

func (size todaysSize) target(limit int) int { return limit + size.off }

func todaysMarshal(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	return marshalListenerEnvelope(t, item)
}
