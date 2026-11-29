-- 20261129042002_answer_questions.up.sql — every question the Envoy listener hands the daemon for
-- one of its agents that is not running, and what the answer loop spends a day
-- (dispatch://INFRA-204).
--
-- answer_questions is store.AnswerQuestion: one row per question and the conversation answering
-- it. identity is what makes a later hand-off the same question: dispatch:<message id> or
-- dispatch:<comment id> for a Dispatch origin, the envelope's dedupe key for an Envoy one; with
-- project and token (the agent the message was handed to, not the conversation it resolved to) it
-- is the question's key, so one message to one agent is one question however often it is handed
-- off and whichever conversation of that agent answers it; a second hand-off of it bumps
-- deliveries and last_seen_at and is not answered again (store.ReceiveQuestion). id is the
-- question's own id, the one answer_tool_calls.question names. session, token, issue and role are
-- the conversation answering it; kind where it came from (a targeted Dispatch message, a mention,
-- a reply on the agent's ask, an agent's Envoy message); handoff the hand-off as received. state is
-- received -> generating -> appended -> posted, or passed_on once a reply the controller must hear
-- of was posted, forwarded to the agent that runs the conversation (forward_delivered once its
-- role topic took it), or dropped. reply_text is what is posted once the reply is decided
-- (appended), reply_kind the model's kind ('' for the daemon's own reply), pass_reason why the
-- question is passed on ('' for none). answer_questions_open is every question still to finish, a
-- forward not yet delivered among them, by project and age (store.OpenQuestions).
--
-- answer_spend is the answer loop's model spend in US dollars, by Legion project token and UTC
-- day, read before an answer is generated and added to after (store.AnswerSpend and
-- store.AddAnswerSpend), so a restart keeps the day's total.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- neither table in any statement, and its migrator applies each migration it embeds that the
-- database has not recorded and refuses no version it does not know (store.Migrate), so it boots
-- with both standing. A rollback leaves the tables and this version's schema_version row as they
-- are, so no statement is owed on the way back and this header carries none: the roll forward
-- finds the version recorded, does not run this file again, and finds every question and the
-- day's spend as this release left them.
create table answer_questions (
  id text primary key,
  project text not null,
  identity text not null,
  session text not null,
  token text not null,
  issue text not null,
  role text not null,
  kind text not null check (kind in ('message', 'mention', 'ask_reply', 'envoy')),
  may_ask_nothing boolean not null,
  handoff jsonb not null,
  state text not null check (state in ('received', 'generating', 'appended', 'posted', 'forwarded', 'passed_on', 'dropped')),
  reply_kind text not null default '',
  reply_text text not null default '',
  pass_reason text not null default '',
  forward_delivered boolean not null default false,
  deliveries integer not null default 1 check (deliveries > 0),
  received_at timestamptz not null,
  last_seen_at timestamptz not null,
  updated_at timestamptz not null,
  unique (project, identity, token)
);

create index answer_questions_open on answer_questions (project, received_at)
  where state in ('received', 'generating', 'appended') or (state = 'forwarded' and not forward_delivered);

-- answer_spend: the answer loop's model spend in US dollars, by Legion project token and UTC day,
-- checked before an answer is generated and added to after, so a restart keeps the day's total.
create table answer_spend (
  project text not null,
  day date not null,
  usd double precision not null check (usd >= 0),
  primary key (project, day)
);
