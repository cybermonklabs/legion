package hook

import (
	"math"
	"regexp"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type recordsCheck func(any) bool

type recordsField struct {
	key      string
	check    recordsCheck
	optional bool
}

func recordsReq(key string, check recordsCheck) recordsField {
	return recordsField{key: key, check: check}
}

func recordsOpt(key string, check recordsCheck) recordsField {
	return recordsField{key: key, check: check, optional: true}
}

func recordsObject(fields ...recordsField) recordsCheck {
	return func(value any) bool {
		object, ok := value.(hookkit.Object)
		if !ok {
			return false
		}
		for _, field := range fields {
			got, present := object.Get(field.key)
			if !present {
				if field.optional {
					continue
				}
				return false
			}
			if !field.check(got) {
				return false
			}
		}
		return true
	}
}

func recordsRefine(check recordsCheck, rule func(hookkit.Object) bool) recordsCheck {
	return func(value any) bool { return check(value) && rule(value.(hookkit.Object)) }
}

func recordsAnyOf(checks ...recordsCheck) recordsCheck {
	return func(value any) bool {
		for _, check := range checks {
			if check(value) {
				return true
			}
		}
		return false
	}
}

func recordsArray(check recordsCheck) recordsCheck {
	return func(value any) bool {
		array, ok := value.([]any)
		if !ok {
			return false
		}
		for _, element := range array {
			if !check(element) {
				return false
			}
		}
		return true
	}
}

func recordsMap(key, check recordsCheck) recordsCheck {
	return func(value any) bool {
		object, ok := value.(hookkit.Object)
		if !ok {
			return false
		}
		for _, field := range object {
			if field.Key == "__proto__" {
				continue
			}
			if !key(field.Key) || !check(field.Value) {
				return false
			}
		}
		return true
	}
}

func recordsIs(want any) recordsCheck {
	return func(value any) bool { return value == want }
}

func recordsEnum(values ...string) recordsCheck {
	return func(value any) bool {
		text, ok := value.(string)
		return ok && contains(values, text)
	}
}

func recordsMatch(pattern *regexp.Regexp) recordsCheck {
	return func(value any) bool {
		text, ok := value.(string)
		return ok && pattern.MatchString(text)
	}
}

func recordsString(value any) bool {
	_, ok := value.(string)
	return ok
}

func recordsText(value any) bool {
	text, ok := value.(string)
	return ok && text != ""
}

func recordsBool(value any) bool {
	_, ok := value.(bool)
	return ok
}

func recordsUnknown(any) bool { return true }

func recordsNumber(value any) bool {
	f, ok := value.(float64)
	return ok && !math.IsInf(f, 0) && !math.IsNaN(f)
}

func recordsTime(value any) bool {
	return recordsNumber(value) && value.(float64) >= 0
}

func recordsSafeInt(value any) bool {
	f, ok := value.(float64)
	return ok && f == math.Trunc(f) && math.Abs(f) <= 9007199254740991
}

func recordsOrdinal(value any) bool {
	return recordsSafeInt(value) && value.(float64) >= 0
}

func recordsPositive(value any) bool {
	return recordsSafeInt(value) && value.(float64) > 0
}

func recordsNullableString(value any) bool {
	return value == nil || recordsString(value)
}

func recordsAt(object hookkit.Object, keys ...string) any {
	var value any = object
	for _, key := range keys {
		next, _ := value.(hookkit.Object)
		value = takesField(next, key)
	}
	return value
}

func recordsHas(object hookkit.Object, key string) bool {
	_, has := object.Get(key)
	return has
}

const recordsDateSource = `(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))`

var (
	recordsDigest    = recordsMatch(regexp.MustCompile(`^[0-9a-f]{64}$`))
	recordsDigits    = recordsMatch(regexp.MustCompile(`^\d+$`))
	recordsDateTime  = recordsMatch(regexp.MustCompile(`^` + recordsDateSource + `T(?:(?:[01]\d|2[0-3]):[0-5]\d(?::[0-5]\d(?:\.\d+)?)?(?:Z|([+-](?:[01]\d|2[0-3]):[0-5]\d)))$`))
	recordsMintedKey = regexp.MustCompile(`^(?:envoy\.role\.forward\.)?(?:publish|agent\.[^.]+)\.(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
	recordsTexts     = recordsArray(recordsText)
	recordsTimes     = recordsMap(recordsText, recordsTime)
	recordsModes     = recordsEnum("aside", "btw", "steer")
	recordsResource  = recordsEnum("message", "comment")
)

var recordsBinding = recordsObject(recordsReq("sessionId", recordsText), recordsReq("journalId", recordsText))

var recordsJournal = recordsObject(recordsReq("journalId", recordsText), recordsReq("incarnation", recordsText))

var recordsEntry = recordsObject(
	recordsReq("kind", recordsIs("entry")),
	recordsReq("entryId", recordsText),
	recordsReq("ordinal", recordsOrdinal),
)

var recordsBytes = recordsObject(
	recordsReq("kind", recordsIs("bytes")),
	recordsReq("fileId", recordsText),
	recordsReq("startByte", recordsOrdinal),
	recordsReq("endByteExclusive", recordsOrdinal),
	recordsReq("digest", recordsDigest),
)

var recordsRowLocation = recordsAnyOf(recordsEntry, recordsRefine(recordsBytes, func(row hookkit.Object) bool {
	return recordsAt(row, "endByteExclusive").(float64) > recordsAt(row, "startByte").(float64)
}))

var recordsPersonFields = []recordsField{
	recordsReq("resource", recordsResource),
	recordsReq("id", recordsText),
	recordsReq("target", recordsText),
	recordsReq("mode", recordsModes),
	recordsReq("attempt", recordsPositive),
	recordsOpt("edited_at", recordsDateTime),
	recordsOpt("direct", recordsIs(true)),
}

var recordsPersonIdentity = recordsObject(recordsPersonFields...)

var recordsAttribution = recordsObject(append(append([]recordsField{}, recordsPersonFields...),
	recordsReq("recipient", recordsText),
	recordsReq("uuid", recordsText),
	recordsOpt("runId", recordsText),
	recordsOpt("takeId", recordsText),
	recordsOpt("contentDigest", recordsDigest),
	recordsOpt("queueAt", recordsTime),
	recordsOpt("queueOutcome", recordsEnum("queued", "refused", "not-known")),
	recordsOpt("clientId", recordsText),
)...)

var recordsRowReference = recordsRefine(recordsObject(
	recordsReq("binding", recordsBinding),
	recordsReq("journal", recordsJournal),
	recordsReq("location", recordsRowLocation),
	recordsOpt("person", recordsAttribution),
), func(row hookkit.Object) bool {
	if recordsAt(row, "binding", "journalId") != recordsAt(row, "journal", "journalId") {
		return false
	}
	return !recordsHas(row, "person") || recordsAt(row, "person", "recipient") == recordsAt(row, "binding", "sessionId")
})

var recordsFrontier = recordsAnyOf(recordsEntry, recordsBytes)

var recordsPrefix = recordsRefine(recordsObject(
	recordsReq("binding", recordsBinding),
	recordsReq("journal", recordsJournal),
	recordsReq("endByteExclusive", recordsOrdinal),
	recordsReq("digest", recordsDigest),
), func(prefix hookkit.Object) bool {
	return recordsAt(prefix, "binding", "journalId") == recordsAt(prefix, "journal", "journalId")
})

var recordsReceipt = recordsRefine(recordsObject(
	recordsReq("binding", recordsBinding),
	recordsReq("journal", recordsJournal),
	recordsReq("frontier", recordsFrontier),
	recordsReq("fence", recordsAnyOf(
		recordsObject(recordsReq("kind", recordsIs("keeper")), recordsReq("generation", recordsText), recordsReq("owner", recordsText)),
		recordsObject(recordsReq("kind", recordsIs("local"))),
	)),
	recordsOpt("recordsThrough", recordsPrefix),
), func(receipt hookkit.Object) bool {
	if recordsAt(receipt, "binding", "journalId") != recordsAt(receipt, "journal", "journalId") {
		return false
	}
	return !recordsHas(receipt, "recordsThrough") ||
		(recordsAt(receipt, "binding", "sessionId") == recordsAt(receipt, "recordsThrough", "binding", "sessionId") &&
			recordsAt(receipt, "binding", "journalId") == recordsAt(receipt, "recordsThrough", "binding", "journalId"))
})

var recordsEffect = recordsRefine(recordsObject(
	recordsReq("kind", recordsIs("conversation")),
	recordsReq("row", recordsRowReference),
	recordsReq("receipt", recordsReceipt),
	recordsReq("confirmedAt", recordsTime),
	recordsOpt("seenAt", recordsTime),
), func(effect hookkit.Object) bool {
	return recordsReceiptCoversRow(recordsAt(effect, "receipt").(hookkit.Object), recordsAt(effect, "row").(hookkit.Object))
})

func recordsReceiptCoversRow(receipt, row hookkit.Object) bool {
	for _, path := range [][]string{{"binding", "sessionId"}, {"binding", "journalId"}, {"journal", "journalId"}, {"journal", "incarnation"}} {
		if recordsAt(receipt, path...) != recordsAt(row, path...) {
			return false
		}
	}
	frontier := recordsAt(receipt, "frontier").(hookkit.Object)
	location := recordsAt(row, "location").(hookkit.Object)
	if takesField(location, "kind") == "bytes" {
		if takesField(frontier, "kind") != "bytes" {
			return false
		}
		for _, key := range []string{"fileId", "startByte", "endByteExclusive", "digest"} {
			if takesField(frontier, key) != takesField(location, key) {
				return false
			}
		}
		return true
	}
	if takesField(frontier, "kind") != "entry" {
		return false
	}
	at, of := takesField(frontier, "ordinal").(float64), takesField(location, "ordinal").(float64)
	return at >= of && (at != of || takesField(frontier, "entryId") == takesField(location, "entryId"))
}

var recordsAnswer = recordsObject(
	recordsReq("kind", recordsIs("dispatch-answer")),
	recordsReq("resource", recordsResource),
	recordsReq("id", recordsText),
	recordsReq("attempt", recordsPositive),
	recordsReq("confirmedAt", recordsTime),
	recordsOpt("target", recordsText),
	recordsOpt("mode", recordsModes),
	recordsOpt("answerId", recordsText),
	recordsOpt("body", recordsString),
	recordsOpt("commandOutcome", recordsEnum("completed", "failed", "not-known")),
)

var recordsRefusal = recordsRefine(recordsObject(
	recordsReq("kind", recordsText),
	recordsOpt("case", recordsText),
), func(refusal hookkit.Object) bool {
	return (takesField(refusal, "kind") == "agent_input_refused") == recordsHas(refusal, "case")
})

var recordsAnswerOutcomes = []recordsCheck{
	recordsObject(recordsReq("kind", recordsIs("answered-side-question")), recordsReq("shown", recordsIs(true)), recordsReq("answer", recordsAnswer)),
	recordsObject(recordsReq("kind", recordsIs("answered-command")), recordsReq("shown", recordsIs(false)), recordsReq("answer", recordsAnswer)),
	recordsObject(recordsReq("kind", recordsIs("stop-not-known")), recordsReq("shown", recordsIs(false)), recordsReq("answer", recordsAnswer)),
	recordsObject(
		recordsReq("kind", recordsEnum("refused", "withdrawn", "failed")),
		recordsReq("shown", recordsIs(false)),
		recordsReq("reason", recordsString),
		recordsOpt("knownToDispatch", recordsIs(true)),
		recordsOpt("refusal", recordsRefusal),
	),
	recordsObject(
		recordsReq("kind", recordsIs("passed-over")),
		recordsReq("shown", recordsIs(false)),
		recordsReq("reason", recordsString),
		recordsOpt("knownToDispatch", recordsIs(true)),
		recordsOpt("heldElsewhere", recordsIs(true)),
		recordsOpt("refusal", recordsRefusal),
	),
}

var recordsConfirmedOutcome = recordsAnyOf(append([]recordsCheck{recordsObject(
	recordsReq("kind", recordsIs("conversation")),
	recordsReq("shown", recordsIs(true)),
	recordsReq("effect", recordsEffect),
)}, recordsAnswerOutcomes...)...)

var recordsUnconfirmedOutcome = recordsAnyOf(append([]recordsCheck{recordsObject(
	recordsReq("kind", recordsIs("conversation")),
	recordsReq("shown", recordsIs(true)),
	recordsReq("row", recordsRowReference),
	recordsReq("writtenAt", recordsTime),
)}, recordsAnswerOutcomes...)...)

var recordsImportedOutcome = recordsObject(
	recordsReq("kind", recordsIs("legacy-unknown")),
	recordsReq("shown", recordsIs("unknown")),
	recordsReq("evidence", recordsAnyOf(
		recordsObject(recordsReq("kind", recordsIs("conversation")), recordsReq("effect", recordsEffect)),
		recordsObject(
			recordsReq("kind", recordsIs("take")),
			recordsReq("source", recordsText),
			recordsReq("fingerprint", recordsText),
			recordsOpt("takenAt", recordsNumber),
		),
		recordsObject(recordsReq("kind", recordsIs("command")), recordsReq("source", recordsText), recordsReq("fingerprint", recordsText)),
	)),
)

var recordsHandledIdentity = recordsObject(
	recordsReq("sessionId", recordsText),
	recordsReq("source", recordsText),
	recordsOpt("sessionMail", recordsBool),
	recordsOpt("eventId", recordsText),
	recordsOpt("moreEventIds", recordsTexts),
	recordsOpt("sourceEventId", recordsText),
	recordsOpt("dedupeKey", recordsText),
	recordsOpt("publicationDigest", recordsText),
	recordsOpt("sender", recordsString),
	recordsOpt("wordsDigest", recordsText),
	recordsOpt("silent", recordsIs(true)),
	recordsOpt("person", recordsPersonIdentity),
)

var recordsDeliveryFacts = []recordsField{
	recordsOpt("messageId", recordsText),
	recordsOpt("logStoredAt", recordsTime),
	recordsOpt("oldestOpenStoredAt", recordsTime),
	recordsOpt("listConfirmedAt", recordsTime),
}

func recordsWithFacts(fields ...recordsField) recordsCheck {
	return recordsObject(append(append([]recordsField{recordsReq("identity", recordsHandledIdentity)}, recordsDeliveryFacts...), fields...)...)
}

var recordsCompletionPayload = recordsAnyOf(
	recordsWithFacts(
		recordsReq("confirmation", recordsIs("confirmed")),
		recordsReq("outcome", recordsAnyOf(recordsConfirmedOutcome, recordsImportedOutcome)),
	),
	recordsWithFacts(
		recordsReq("confirmation", recordsIs("unconfirmed-host")),
		recordsReq("outcome", recordsUnconfirmedOutcome),
	),
)

var recordsInitializationPayload = recordsObject(
	recordsReq("firstUpgradedAt", recordsTime),
	recordsReq("checkpoint", recordsObject(
		recordsReq("sources", recordsArray(recordsRefine(recordsObject(
			recordsReq("source", recordsText),
			recordsReq("incarnation", recordsText),
			recordsOpt("fingerprint", recordsText),
			recordsOpt("position", recordsOrdinal),
		), func(source hookkit.Object) bool {
			return recordsHas(source, "fingerprint") || recordsHas(source, "position")
		}))),
		recordsOpt("recordsThrough", recordsPrefix),
		recordsOpt("unfencedWrite", recordsText),
	)),
)

var recordsCommandPayload = recordsAnyOf(
	recordsObject(
		recordsReq("identity", recordsHandledIdentity),
		recordsReq("command", recordsText),
		recordsReq("state", recordsEnum("queued", "result-not-known")),
	),
	recordsObject(
		recordsReq("identity", recordsHandledIdentity),
		recordsReq("command", recordsText),
		recordsReq("state", recordsIs("started")),
		recordsOpt("process", recordsObject(recordsReq("pid", recordsPositive), recordsReq("started", recordsText))),
	),
	recordsObject(
		recordsReq("identity", recordsHandledIdentity),
		recordsReq("command", recordsText),
		recordsReq("state", recordsIs("answered")),
		recordsReq("answer", recordsAnswer),
	),
)

var recordsAnswerFields = []recordsField{
	recordsReq("answer", recordsEnum("taken", "later", "held", "unknown", "went-back")),
	recordsOpt("by", recordsText),
	recordsOpt("since", recordsTime),
}

var recordsTopicChanges = recordsArray(recordsObject(
	recordsReq("id", recordsText),
	recordsReq("topic", recordsText),
	recordsReq("kind", recordsEnum("follow", "unfollow")),
	recordsOpt("wasFollowed", recordsIs(true)),
))

var recordsNativePayload = recordsObject(
	recordsOpt("changes", recordsTopicChanges),
	recordsOpt("libraryChanges", recordsTopicChanges),
	recordsOpt("answered", recordsTexts),
	recordsOpt("list", recordsObject(
		recordsReq("topics", recordsTexts),
		recordsOpt("leavesOut", recordsArray(recordsObject(recordsReq("topic", recordsText), recordsReq("what", recordsTexts)))),
		recordsReq("at", recordsObject(
			recordsReq("logId", recordsText),
			recordsReq("listSeq", recordsDigits),
			recordsReq("write", recordsText),
			recordsOpt("cameBy", recordsDigits),
			recordsOpt("untold", recordsTexts),
		)),
	)),
	recordsOpt("wholeList", recordsEnum("asked", "over")),
	recordsOpt("pathChangeSaved", recordsText),
	recordsOpt("connectedAt", recordsTime),
	recordsOpt("connectedAtEnvoy", recordsTime),
	recordsOpt("connectedAtUnsure", recordsIs(true)),
	recordsOpt("recordLostAt", recordsTime),
	recordsOpt("repeats", recordsTexts),
	recordsOpt("replaces", recordsArray(recordsObject(
		recordsReq("session", recordsText),
		recordsReq("path", recordsEnum("native", "relay")),
		recordsOpt("connectedAt", recordsAnyOf(recordsTime, recordsIs("not-known"))),
		recordsOpt("connectedAtUnsure", recordsIs(true)),
		recordsOpt("lastHandledStoredAt", recordsTime),
		recordsOpt("oldestOpenStoredAt", recordsTime),
		recordsOpt("listConfirmedAt", recordsTime),
		recordsOpt("answer", recordsObject(recordsAnswerFields...)),
	))),
	recordsOpt("replaced", recordsArray(recordsObject(append([]recordsField{recordsReq("session", recordsText)}, recordsAnswerFields...)...))),
	recordsOpt("projectRecord", recordsString),
	recordsOpt("notices", recordsArray(recordsObject(
		recordsReq("id", recordsText),
		recordsReq("text", recordsText),
		recordsOpt("replaces", recordsText),
		recordsOpt("gapId", recordsText),
	))),
	recordsOpt("gaps", recordsTexts),
)

var recordsFollowLists = recordsObject(
	recordsOpt("topics", recordsTexts),
	recordsOpt("asked", recordsTexts),
	recordsOpt("unfollowed", recordsTexts),
	recordsOpt("unreleasedShortKeys", recordsTexts),
)

var recordsFollowPayload = recordsAnyOf(
	recordsObject(
		recordsReq("topics", recordsTexts),
		recordsOpt("asked", recordsTexts),
		recordsOpt("unfollowed", recordsTexts),
		recordsOpt("unreleasedShortKeys", recordsTexts),
		recordsReq("operation", recordsIs("replace")),
		recordsOpt("since", recordsTimes),
		recordsOpt("ended", recordsTimes),
		recordsOpt("rowTaken", recordsIs(true)),
		recordsOpt("native", recordsNativePayload),
	),
	recordsObject(
		recordsReq("operation", recordsIs("change")),
		recordsReq("added", recordsFollowLists),
		recordsReq("removed", recordsFollowLists),
		recordsOpt("rowTaken", recordsIs(true)),
		recordsOpt("native", recordsNativePayload),
	),
)

var recordsDebt = recordsAnyOf(
	recordsObject(recordsReq("kind", recordsIs("card")), recordsReq("subject", recordsText), recordsReq("raw", recordsText)),
	recordsObject(
		recordsReq("kind", recordsIs("answer")),
		recordsReq("key", recordsText),
		recordsReq("reply", recordsObject(
			recordsOpt("body", recordsString),
			recordsOpt("error", recordsString),
			recordsOpt("followUp", recordsBool),
		)),
		recordsOpt("mayBeStored", recordsIs(true)),
		recordsOpt("delivery", recordsObject(
			recordsReq("resource", recordsResource),
			recordsReq("id", recordsText),
			recordsReq("attempt", recordsPositive),
			recordsReq("mode", recordsModes),
			recordsReq("replyFields", recordsMap(recordsString, recordsString)),
			recordsReq("issueKey", recordsNullableString),
			recordsReq("body", recordsString),
			recordsOpt("bodyTruncated", recordsBool),
			recordsOpt("broadcastId", recordsString),
			recordsOpt("direct", recordsIs(true)),
		)),
	),
	recordsObject(recordsReq("kind", recordsIs("none")), recordsOpt("movedTo", recordsText)),
)

var recordsEnvelope = recordsObject(
	recordsReq("format", recordsPositive),
	recordsReq("required", recordsBool),
	recordsReq("sessionId", recordsText),
	recordsReq("journalId", recordsText),
	recordsReq("id", recordsText),
	recordsReq("recordedAt", recordsTime),
	recordsReq("kind", recordsText),
	recordsOpt("payload", recordsUnknown),
)

var recordsOptionalKinds = map[string]bool{"native-session": true, "notice-shown": true, "operator-replay": true}

var recordsPayloads = map[string]recordsCheck{
	"initialization": recordsInitializationPayload,
	"completion":     recordsCompletionPayload,
	"display-confirmed": recordsObject(
		recordsReq("completionId", recordsText),
		recordsReq("effect", recordsEffect),
	),
	"acceptance-attempt": recordsObject(
		recordsReq("identity", recordsHandledIdentity),
		recordsReq("acceptedAt", recordsTime),
		recordsOpt("stoppedAt", recordsTime),
		recordsOpt("takenAt", recordsTime),
	),
	"hand-over":     recordsObject(recordsReq("identity", recordsHandledIdentity)),
	"command-state": recordsCommandPayload,
	"person-row": recordsAnyOf(
		recordsObject(recordsReq("identity", recordsHandledIdentity), recordsReq("row", recordsRowReference)),
		recordsObject(recordsReq("identity", recordsHandledIdentity), recordsReq("attribution", recordsAttribution)),
	),
	"owed": recordsWithFacts(recordsReq("debt", recordsDebt)),
	"gap": recordsObject(
		recordsReq("gapId", recordsText),
		recordsReq("effect", recordsEffect),
		recordsReq("detail", recordsString),
	),
	"follow-change": recordsFollowPayload,
	"relay-position": recordsObject(
		recordsReq("consumer", recordsText),
		recordsReq("sequence", recordsOrdinal),
		recordsOpt("follows", recordsTimes),
		recordsOpt("ended", recordsTimes),
		recordsOpt("drain", recordsObject(recordsReq("owed", recordsArray(recordsObject(
			recordsReq("seq", recordsOrdinal),
			recordsReq("subject", recordsText),
			recordsReq("stored_at", recordsText),
		))))),
	),
	"removal": recordsObject(
		recordsReq("eventId", recordsText),
		recordsReq("topics", recordsTexts),
		recordsReq("state", recordsEnum("taken-out", "refused", "committed", "reported")),
	),
	"session-thread": recordsObject(recordsReq("thread", recordsText)),
	"queued-input": recordsObject(
		recordsReq("identity", recordsHandledIdentity),
		recordsReq("thread", recordsText),
		recordsReq("digest", recordsText),
		recordsOpt("clientId", recordsText),
		recordsReq("process", recordsObject(
			recordsReq("pid", recordsPositive),
			recordsOpt("started", recordsText),
			recordsOpt("generation", recordsString),
		)),
	),
	"native-session": recordsNativePayload,
	"notice-shown": recordsObject(
		recordsReq("noticeId", recordsText),
		recordsReq("effect", recordsEffect),
	),
	"operator-replay": recordsObject(
		recordsReq("messageId", recordsText),
		recordsReq("givenAt", recordsTime),
		recordsReq("effect", recordsEffect),
	),
}
