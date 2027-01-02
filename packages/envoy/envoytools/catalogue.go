package envoytools

import (
	"fmt"
	"strings"
)

const instructions = "Use Envoy tools to message sessions, subscribe to events or manage role claims. " +
	"For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
	"Load the `using-dispatch` skill for the workflow."

var publishableKinds = []string{"slack", "legion", "ghostwispr", "whatsapp", "team"}

var storedKinds = append([]string{"agent", "dispatch", "github"}, publishableKinds...)

var shortNamespaces = []string{"github", "dispatch", "agent", "role", "team", "slack", "legion", "ghostwispr", "whatsapp", "envoy"}

func storedDelivery(stored string, kinds []string) string {
	return stored + " (" + strings.Join(kinds, ", ") + "). A session subscribed when a message is published can receive it " +
		"after it returns or restarts. Storage does not confirm that anyone read the message."
}

var sessionStateGuide = "By default, a session is `live` for 5 minutes after `last_seen`, its last registration. " +
	"It is then `unresponsive` through one hour after `last_seen`. " +
	"It is `gone` after more than an hour or if it has no registration. " +
	"The listener can return `unresponsive` past that hour if the session's plugin answers its probe. " +
	"Use the session status the listener returns, not your own age calculation from `last_seen`. " + unresponsiveRule

const deliveryContract = "Use `at` for freshness, not to order deliveries across topics."

const publishCounts = "`recipients` counts other subscribed sessions, including stopped sessions. " +
	"`recipients_connected` counts recipients with live registrations, not checked connections. Missing counts mean unknown, not zero."

var publishedDelivery = "Use `envoy_send` to message a session directly. " +
	"Envoy refuses publishes under `notifications.agent.`, `notifications.dispatch.`, `notifications.github.` and `notifications.ci.`. " +
	"It refuses `notifications.team.program.`, which is kept for programs. " +
	"It also refuses `notifications.legion.wake`, `notifications.legion.<project>.wake`, `notifications.legion.<project>.reports` " +
	"and `notifications.legion.<project>.input.v1.`. " +
	"It refuses every topic under `notifications.envoy.`, where Envoy's own programs write. " +
	"It refuses a topic in which a part between two dots is empty or holds `*`, `>`, white space or a control character. " +
	storedDelivery("Envoy stores messages on the other topics it captures", publishableKinds)

const notSentGuide = "Retry later if the error says the message was not sent and does not report an uncertain earlier attempt. " +
	"An earlier attempt can store the message even if the last attempt did not send it."

var topicGuide = "\n\nTopic guide\n" +
	"- Start with `notifications.` or a literal namespace (" + strings.Join(shortNamespaces, ", ") + "). " +
	"Envoy adds the missing prefix. Use `*` for one token and `>` for one or more trailing tokens. " +
	"Use a literal first token. Patterns that reach private topics you cannot read may stay local without a warning. " +
	"A trailing `>` does not match the base. Envoy adds `<subject>` for a literal `<subject>.>`.\n" +
	"- Team: subscribe to `notifications.team.<name>.>` before the publish. " +
	"Use `agent.<session_id>` only for your own inbox. Messages on `notifications.role.<role>` are routed to the role holder, set with `envoy_role_set`.\n" +
	"- GitHub: in owner, repository, branch, tag and workflow file names, write `_` for each dot, `*`, `>`, white space and control character. " +
	"For example, use `github.acme.site_io` for `acme/site.io`.\n" +
	"- Pull request: subscribe to `github.<owner>.<repo>.pr.<n>.>`. " +
	"The base topic carries lifecycle events, such as `opened`, `synchronize`, `closed` and `dequeued`. " +
	"Read `merged`, `merge_commit_sha`, `merged_by` and `head_sha` on `closed`. " +
	"Read `reason` on `dequeued`, `auto_merge_enabled` or `auto_merge_disabled`. " +
	"The other topics end in `.comment`, `.review`, `.mention`, `.checks` or `.merge_state`.\n" +
	"- Checks: wait for `.checks` with the commit's `sha`. For the same `sha`, an event with " +
	"`superseded_settlement: \"true\"` updates an earlier settlement. " +
	"Read each run by its own ID in `check_run_details`, same-named runs included, with its `group` and `disposition`. " +
	"`run_counts` counts them, `failing_checks` links the current failed ones and `superseded_run_ids` names replaced ones. " +
	"Report all passed only if that list is readable, not empty and holds only `current` runs in the `passed` group. " +
	"If the list is missing, empty or unreadable, the result is unknown. An `unresolved` run makes it incomplete. " +
	"Keep a run you hold for that commit until a settlement lists its ID or names it in `superseded_run_ids`. " +
	"`check_runs` and the status groups hold one run per name and can hide a failure. " +
	"A `skipped` run did not run on that commit. For each `statuses` context, keep the latest `created_at`. " +
	"Keep a context when the next settlement omits it. " +
	"Read `references/check-settlement.md` in the Envoy skill for the check and status fields.\n" +
	"- Merge conflicts: subscribe to the pull request family above. Envoy sends `.merge_state` to your inbox once per conflicting head. " +
	"Read `head_sha` and `base_ref` to identify the conflict.\n" +
	"- Other GitHub topics end in `issue.<n>`, `issue.<n>.comment`, `issue.<n>.mention`, `mention`, " +
	"`push.branch.<name>`, `push.tag.<name>` or `workflow.<file>.<action>`. Pull-request runs normally appear in checks instead. " +
	"To wait for one workflow run of a pull request, subscribe to `github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>` " +
	"and read `run_id`, `run_attempt`, `head_sha` and `conclusion`. " +
	"Only a topic that names `pr_workflow` receives these runs: the pull request family above and a repository-wide wildcard do not. " +
	"If the listener publishes CI copies, use `github.<owner>.<repo>.ci.>` or `github.<owner>.<repo>.ci.<event>.<token>`. " +
	"The last token is the action, or the state for a `status` event. A copy holds only the body fields Dispatch's CI intake reads. " +
	"A repository-wide wildcard alone does not receive CI copies.\n" +
	"- Dispatch: use `dispatch.issue.<PROJECT>.<KEY>.>` for issue events, `dispatch.document.<PROJECT>.<slug>.>` " +
	"for document events and `dispatch.project.<PROJECT>.>` for project events. " +
	"`dispatch.record.<PROJECT>.<KEY>.>` carries `plan.recorded`, `step.recorded`, and `milestone.recorded`. " +
	"Only the Legion controller displays these quiet deliveries. Read `GET /api/v2/issues/<KEY>/steps` for the run state " +
	"and `GET /api/v2/issues/<KEY>?include=milestones` for milestones.\n" +
	"- Other topics: `slack.<team>.<channel>.message|mention`, " +
	"`slack.<team>.<channel>.thread.<ts>.message|mention`, `ghostwispr.<session>.<kind>`, " +
	"`whatsapp.<phone>.<jid>.<kind>` and `envoy.exceptions.<original-topic>`. " +
	"Replace the dot in a Slack thread timestamp with `_` in the topic only."

const noSocketRefusal = " With no `ENVOY_AGENT_SOCKET`, this tool gives a `NO_SOCKET` tool error that names the missing local registration, and sends nothing."

func metadataFields() []field {
	return []field{
		{name: "in_reply_to", kind: text},
		{name: "supersedes", kind: text},
		{name: "urgency", kind: choice, choices: []string{"low", "med", "high", "blocking"},
			description: "How soon the recipient should act: low, med, high or blocking. This does not change delivery order or speed."},
		{name: "expects_reply", kind: expectsReply,
			description: `Choose one JSON value: false (no reply wanted), "optional" (reply if useful, but nothing waits), "required" (the sender waits for an answer).`},
		{name: "expires_at", kind: integer},
	}
}

func messageFields() []field {
	return append([]field{{name: "message", kind: text, required: true}}, metadataFields()...)
}

func filterFields() []field {
	return []field{
		{name: "machine", kind: text, description: "Select one machine ID. Without it and without all_machines, the broadcast reaches sessions on this machine (ENVOY_MACHINE_ID, else the host name)."},
		{name: "local", kind: boolean, description: "Select sessions on this machine, the default. It cannot be combined with machine or all_machines."},
		{name: "all_machines", kind: boolean, description: "Include sessions on every machine."},
		{name: "dir", kind: text, description: "Select sessions whose working directory contains this text."},
		{name: "title", kind: text, description: "Select sessions whose title contains this text."},
		{name: "untitled", kind: boolean, description: "Include untitled sessions."},
	}
}

var catalogue = []spec{
	{
		name: "envoy_subscribe", command: []string{"topic", "follow"}, local: true,
		description: "Subscribe this session to Envoy topics. " +
			"The result lists the topics as `added`, `already` followed, or `refused` with a reason. Read the refusals and `warnings`. " +
			"A registered topic receives nothing until a stream captures it. " +
			"On a returned `registration_error`, the session retries registration for topics it still follows. " +
			"A project refusal removes only the refused topics. " +
			"A thrown error does not confirm a follow. " +
			"A local follow is not proof of registration. " +
			storedDelivery("Envoy stores messages on these notification topics", storedKinds) + " " + deliveryContract + noSocketRefusal + topicGuide,
		fields: []field{{name: "topics", kind: texts, required: true, description: "Topic patterns. See the topic guide."}},
		call:   callSubscribe,
	},
	{
		name: "envoy_unsubscribe", command: []string{"topic", "unfollow"}, local: true,
		description: "Remove subscriptions from this session. Use the same topic forms as `envoy_subscribe`. " +
			"Removing `<subject>.>` also removes `<subject>`, unless you subscribed to `<subject>` by its own name. " +
			"Omit `topics` to remove all subscriptions you can remove. " +
			"The result lists the topics as `removed` or `kept`. The session's own inbox and the topics of its role are `kept`. " +
			"On a returned `registration_error`, the removal is saved and the session retries it." + noSocketRefusal,
		fields: []field{{name: "topics", kind: texts}},
		call:   callUnsubscribe,
	},
	{
		name: "envoy_list", command: []string{"topic", "list"}, local: true,
		description: "List this session's Envoy topic subscriptions and where each came from." + noSocketRefusal,
		call:        callList,
	},
	{
		name: "envoy_inbox", command: []string{"inbox", "view"}, local: true,
		description: "Read up to 50 recent Envoy deliveries for this session, newest first." + noSocketRefusal,
		call:        callInbox,
	},
	{
		name: "envoy_send", command: []string{"session", "send"},
		description: "Send a direct message to one Envoy session. Check `recipient` in the result. " +
			fmt.Sprintf("Envoy queues the message for up to %d hours if `state` is ", duplicateWindowHours) +
			"`stopped` (no receiving connection found) or `no_receiver` (the session advertises no way to receive messages in its conversation). " +
			"Wait for the recipient to accept messages instead of resending or choosing another recipient. " +
			"Do not redirect a stored send just because the recipient is unresponsive. " +
			"A queue result does not justify replacing a session or taking its claims. Check its registry state. " +
			"If `state` is `no_receiver`, the result has no `recipient_state`. " +
			"Otherwise the tool uses `live` if an older listener omits `recipient_state`. " +
			"A `202` answer, which means that the listener kept the message, gives a result with `state: \"kept\"` and `kept_until`, the time until which the listener keeps it. " +
			"If the send returns an error that leaves storage uncertain, follow the retry instructions in that error. A key in the error is not always safe to reuse. " +
			notSentGuide + " " + sessionStateGuide,
		fields: append(append([]field{{name: "session_id", kind: text, required: true,
			description: "Recipient's Envoy address. Use `session_id` from the delivery's `reply_with` call, or find a session with `envoy_sessions`."}},
			messageFields()...),
			field{name: "idempotency_key", kind: text, description: "Reuse the error's key only if it says it is safe. Retry with the same recipient and message " +
				fmt.Sprintf("within %d hours. If Envoy cannot recognize a repeat, check with the recipient first. Omit for a new message.", duplicateWindowHours)}),
		keyed: true,
		call:  callSend,
	},
	{
		name: "envoy_publish", command: []string{"topic", "publish"},
		description: "Publish to a full `notifications.` topic. Use `notifications.team.<name>.all` for a team's subscribers. " +
			"Use `notifications.role.<role>` for a role holder.\n" +
			"- Team or other stored topic: reach sessions subscribed when you publish. " + publishCounts + "\n" +
			"- Role: Envoy can store a copy for a live holder without naming that holder to you. " +
			"If the sender holds the role, Envoy skips delivery. If no live holder exists, Envoy can hand the message to Legion instead of keeping it.\n" +
			"- `kept` means Envoy stored the message for the role. The next live holder can receive it before `kept_until`, " +
			"normally one hour after storage. A named sending session can get an expiry notice. " +
			"Without a sending session, Envoy normally refuses to keep it.\n" +
			"- If storage is uncertain, check whether the message arrived before publishing again. " +
			"If Envoy confirms nothing was stored or handed off, use another authorized route if needed. " +
			"Each new publish uses a new key. Envoy refuses topics it confirms are uncaptured.\n" +
			publishedDelivery + " " + notSentGuide + "\n\n" + sessionStateGuide,
		fields: append([]field{{name: "topic", kind: text, required: true}}, messageFields()...),
		call:   callPublish,
	},
	{
		name: "envoy_role_set", command: []string{"role", "claim"}, local: true,
		description: "Claim a named role for this session. Envoy routes `notifications.role.<role>` messages to the holder. " +
			"A session holds one role: a new role gives the older one back, and a role that Legion gave stays. " +
			"The socket's refusals `role_fixed`, `refused` and `not_connected` each give a tool error." + noSocketRefusal,
		fields: []field{{name: "role", kind: text, required: true}},
		call:   callRoleSet,
	},
	{
		name: "envoy_role_get", command: []string{"role", "view"},
		description: "Find a role's holder. Read `holder_state` and `last_seen` when Envoy returns them. " +
			"A refusal may name a holder that is not live. Envoy can report `unclaimed` if you cannot see the holder. " +
			"A lookup never releases a claim. " + sessionStateGuide,
		fields: []field{{name: "role", kind: text, required: true}},
		call:   callRoleGet,
	},
	{
		name: "envoy_whoami", command: []string{"session", "view"},
		description: "Get this session's address, machine and directory. Share a nonempty `session_id` for replies.",
		call:        callWhoami,
	},
	{
		name: "envoy_sessions", command: []string{"session", "list"},
		description: "List live or unresponsive Envoy sessions. Filter by `machine`, `dir` or `title`, or omit the filters. " +
			"The list omits gone sessions. `last_seen` is in Unix milliseconds. " + sessionStateGuide,
		fields: []field{{name: "machine", kind: text}, {name: "dir", kind: text}, {name: "title", kind: text}},
		call:   callSessions,
	},
	{
		name: "slack_post", command: []string{"slack", "message", "send"},
		description: "Post to Slack as the bot whose token is the secrets broker secret that `SLACK_POST_SECRET_NAME` names. The session's deployment sets that variable. " +
			"Where it is unset, empty or not an uppercase broker secret name, the tool posts nothing and asks the broker nothing; post with the Slack tool your deployment's instructions name. " +
			"The tool requests the token from the secrets broker. The session never receives the token. " +
			"The tool posts only in Slack channels and never sends a person a direct message. " +
			"`channel` must be a channel ID that starts with `C`. A direct message (`D...`), person (`U...` or `W...`) or `G...` ID is refused before anything is sent. " +
			"So is a conversation that Slack's `conversations.info` calls a direct message or a group direct message. " +
			"Slack returns the new message's `ts`. A Slack refusal includes its error code. " +
			"If Slack returns `not_in_channel`, get that bot added to the channel before you retry. " +
			"If Envoy reports a credential refusal, nothing was posted. Read the reason and the broker's state, such as waiting for approval or denied. " +
			"Envoy makes one post attempt. If Slack does not answer, it may have posted the message. Check the channel or thread instead of retrying.",
		fields: []field{
			{name: "channel", kind: text, required: true, min: 1,
				description: "Slack channel ID that starts with `C`, such as `C0123ABCD`. Use `channel_id` from a mention. Never a direct message (`D...`), person (`U...`, `W...`) or `G...` ID."},
			{name: "thread_ts", kind: text, min: 1,
				description: "Reply to the thread's root `ts`. For a mention, use its original `thread_ts` or, if absent, its `ts`. Omit for a new post."},
			{name: "text", kind: text, required: true, min: 1, max: 4000, description: "Message in Slack mrkdwn, up to 4000 characters."},
		},
		call: callSlackPost,
	},
	{
		name: "envoy_broadcast", command: []string{"session", "broadcast"},
		description: "Send one direct message to each session of a filtered listing, other than this session. " +
			"With `dry_run`, read the whole listing and return `items` and `total` without sending. " +
			"A send reads the listing again, so it can reach a different set than an earlier dry run; it returns `invocation_id`, `total`, " +
			"and each recipient in `sent` (with the listener's answer) or `failed`. Each recipient's idempotency key comes from the invocation ID and its session ID. " +
			"If any write failed, the tool returns an error that lists each recipient's step; when a write may have landed, send again with the same `invocation_id` " +
			"and inputs, and no recipient gets the message twice. Use `envoy_send` for one recipient.",
		fields: append(filterFields(),
			field{name: "message", kind: text, description: "Message text. Required unless dry_run is true."},
			field{name: "dry_run", kind: boolean, description: "Read and return the listing without sending."},
			field{name: "invocation_id", kind: text, description: "UUID from which each recipient's key is derived; omit it for a new broadcast."}),
		check: checkBroadcast,
		call:  callBroadcast,
	},
}
