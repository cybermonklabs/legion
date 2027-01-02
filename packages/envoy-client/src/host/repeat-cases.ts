import { digestOfWords, type HandledIdentity } from "./identity";

export type RepeatCase = {
  readonly name: string;
  readonly held: HandledIdentity;
  readonly next: HandledIdentity;
  readonly hours: number;
  readonly repeats: boolean;
};

const RECIPIENT = "recipient-a";
const MINTED_KEY = "publish.0123456789abcdef0123456789abcdef";

export const HELD_SUMMARY = "the build is green";
const summaryDigest = (summary: string): string => digestOfWords(JSON.stringify([summary]));

const EVENT: HandledIdentity = {
  sessionId: RECIPIENT,
  source: "dispatch",
  eventId: "event-1",
  dedupeKey: "dispatch:issue:1",
};
const MAIL: HandledIdentity = {
  sessionId: RECIPIENT,
  source: "agent",
  sessionMail: true,
  eventId: "mail-1",
  dedupeKey: MINTED_KEY,
  sender: "ses_sender",
  wordsDigest: summaryDigest(HELD_SUMMARY),
};
const PERSON = {
  resource: "comment",
  direct: true,
  id: "019c0000-0000-7000-8000-000000000002",
  target: `session:${RECIPIENT}`,
  mode: "steer",
  attempt: 1,
  edited_at: "2026-12-27T11:59:00Z",
} as const;
const POST: HandledIdentity = {
  sessionId: RECIPIENT,
  source: "dispatch",
  eventId: "post-1",
  dedupeKey: "dispatch:message:1",
  person: PERSON,
};
const RETRY: HandledIdentity = {
  ...POST,
  eventId: "post-2",
  person: { ...PERSON, attempt: 2 },
};
const SENT_KEY = `agent.${RECIPIENT}.${PERSON.id}:${PERSON.target}:${PERSON.mode}`;
const { dedupeKey: _postKey, ...KEYLESS_POST } = POST;
const { dedupeKey: _retryKey, ...KEYLESS_RETRY } = RETRY;

const CASES: readonly RepeatCase[] = [
  {
    name: "one event by two routes",
    held: EVENT,
    next: { ...EVENT, dedupeKey: "dispatch:session:1" },
    hours: 100,
    repeats: true,
  },
  {
    name: "one dedupe key under two event ids",
    held: EVENT,
    next: { ...EVENT, eventId: "event-2" },
    hours: 100,
    repeats: true,
  },
  {
    name: "one event id and one dedupe key from two sources",
    held: { ...EVENT, source: "github", dedupeKey: MINTED_KEY },
    next: { ...EVENT, source: "slack", dedupeKey: MINTED_KEY },
    hours: 1,
    repeats: false,
  },
  {
    name: "one publication from two sources",
    held: { ...EVENT, source: "github", dedupeKey: "github-key", publicationDigest: "digest-1" },
    next: {
      ...EVENT,
      source: "slack",
      eventId: "event-2",
      dedupeKey: "slack-key",
      publicationDigest: "digest-1",
    },
    hours: 100,
    repeats: true,
  },
  {
    name: "one session's message with the same key under another event id",
    held: MAIL,
    next: { ...MAIL, eventId: "mail-2" },
    hours: 100,
    repeats: true,
  },
  {
    name: "one session's message with the same key and other words",
    held: MAIL,
    next: { ...MAIL, eventId: "mail-2", wordsDigest: summaryDigest("the build is red") },
    hours: 1,
    repeats: false,
  },
  {
    name: "one session's message with the same event id and other words",
    held: MAIL,
    next: { ...MAIL, wordsDigest: summaryDigest("the build is red") },
    hours: 1,
    repeats: false,
  },
  {
    name: "another session's message with the same event id, key and words",
    held: MAIL,
    next: { ...MAIL, sender: "ses_other" },
    hours: 1,
    repeats: false,
  },
  {
    name: "the same attempt of a person's post under another event id and key",
    held: POST,
    next: { ...POST, eventId: "post-1-again", dedupeKey: "dispatch:message:1-again" },
    hours: 100,
    repeats: true,
  },
  {
    name: "the same attempt in another mode under an event id and a key of its own",
    held: POST,
    next: {
      ...POST,
      eventId: "post-1-aside",
      dedupeKey: "dispatch:message:1-aside",
      person: { ...PERSON, mode: "aside" },
    },
    hours: 100,
    repeats: true,
  },
  {
    name: "the same attempt with its edit time written in another way",
    held: POST,
    next: {
      ...POST,
      eventId: "post-1-respelled",
      dedupeKey: "dispatch:message:1-respelled",
      person: { ...PERSON, edited_at: "2026-12-27T13:59:00.000+02:00" },
    },
    hours: 100,
    repeats: true,
  },
  {
    name: "the same comment sent to another recipient that this session also is",
    held: POST,
    next: {
      ...POST,
      eventId: "post-1-role",
      dedupeKey: "dispatch:message:1-role",
      person: { ...PERSON, target: "role:reviewer" },
    },
    hours: 1,
    repeats: false,
  },
  {
    name: "a person's Retry under the same key",
    held: POST,
    next: RETRY,
    hours: 71,
    repeats: true,
  },
  {
    name: "a person's Retry under the same key",
    held: POST,
    next: RETRY,
    hours: 73,
    repeats: false,
  },
  {
    name: "a person's Retry where no key names the message",
    held: KEYLESS_POST,
    next: KEYLESS_RETRY,
    hours: 71,
    repeats: true,
  },
  {
    name: "a person's Retry where no key names the message",
    held: KEYLESS_POST,
    next: KEYLESS_RETRY,
    hours: 73,
    repeats: false,
  },
  {
    name: "a person's Retry under an event id and a key of its own",
    held: POST,
    next: { ...RETRY, dedupeKey: "dispatch:message:1-retry" },
    hours: 1,
    repeats: false,
  },
  {
    name: "a corrected text of the same attempt under an event id and a key of its own",
    held: POST,
    next: {
      ...POST,
      eventId: "post-1-corrected",
      dedupeKey: "dispatch:message:1-corrected",
      person: { ...PERSON, edited_at: "2026-12-27T12:01:00Z" },
    },
    hours: 1,
    repeats: false,
  },
  {
    name: "a corrected text of the same attempt under the same key",
    held: POST,
    next: {
      ...POST,
      eventId: "post-1-corrected",
      person: { ...PERSON, edited_at: "2026-12-27T12:01:00Z" },
    },
    hours: 1,
    repeats: false,
  },
  {
    name: "a person's Retry with corrected words under the same key",
    held: POST,
    next: { ...RETRY, person: { ...PERSON, attempt: 2, edited_at: "2026-12-27T12:01:00Z" } },
    hours: 1,
    repeats: false,
  },
  {
    name: "a second Retry of words that were corrected before the first one",
    held: { ...RETRY, person: { ...PERSON, attempt: 2, edited_at: "2026-12-27T12:01:00Z" } },
    next: {
      ...POST,
      eventId: "post-3",
      person: { ...PERSON, attempt: 3, edited_at: "2026-12-27T12:01:00Z" },
    },
    hours: 71,
    repeats: true,
  },
  {
    name: "a person's post that also comes as an ordinary event",
    held: POST,
    next: { ...POST, person: undefined, dedupeKey: "dispatch:issue:post-1" },
    hours: 100,
    repeats: true,
  },
  {
    name: "a person's Retry under the key that ends in its attempt's number",
    held: { ...POST, dedupeKey: SENT_KEY },
    next: { ...RETRY, dedupeKey: `${SENT_KEY}:2` },
    hours: 1,
    repeats: false,
  },
];

const comesLate = ({ person, ...identity }: HandledIdentity): HandledIdentity => ({
  ...identity,
  lateMessage: person,
});

const LATE_CASES = CASES.filter(({ held }) => held.person !== undefined).flatMap((one) => {
  const held = comesLate(one.held);
  if (one.next.person === undefined) return [{ ...one, name: `${one.name}, the post late`, held }];
  const next = comesLate(one.next);
  return [
    { ...one, name: `${one.name}, both late`, held, next },
    { ...one, name: `${one.name}, the first late`, held },
    { ...one, name: `${one.name}, the second late`, next },
  ];
});

export const REPEAT_CASES: readonly RepeatCase[] = [...CASES, ...LATE_CASES];
