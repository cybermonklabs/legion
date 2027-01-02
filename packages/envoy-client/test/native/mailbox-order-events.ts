import type { MailboxOrder } from "./mailbox-orders";

const READS_MAX = 3;
const PAUSES_MS = [5_000, 10_000, 20_000];

export const EVENTS = {
  "a message is stored": (one) => one.sends(one.service.stores()),
  "a message is stored by an older list": (one) =>
    one.service.list > 1n && one.sends(one.service.stores("message", one.service.list - 1n)),
  "a message that is too large is stored": (one) => one.sends(one.service.stores("too_large")),
  "a message of a newer format is stored": (one) => one.sends(one.service.stores("newer_format")),
  "a message that cannot be read is stored": (one) => one.sends(one.service.stores("unreadable")),
  "the last message is copied again": (one) => one.sends(one.service.storesAgain(-1)),
  "the first message is copied again": (one) => one.sends(one.service.storesAgain(0)),
  "a lost message is copied again": (one) => one.sends(one.service.storesLost()),
  "fan-out stores a gap": (one) => one.sends(one.service.storesGap()),
  "a message is lost on its way": (one) => one.service.losesNext(),
  "a further loss joins the gaps": (one) => one.service.joinsGaps(),
  "a copy is hidden": (one) => one.service.hides(true),
  "a hidden copy comes to light": (one) => one.service.hides(false),
  "another program confirms one": (one) => one.service.confirmsElsewhere("one"),
  "another program confirms all": (one) => one.service.confirmsElsewhere("all"),
  "another program confirms the gaps": (one) => one.service.confirmsGapsElsewhere(),
  "the records are restored": (one) => one.service.restoresRecords(),
  "the mailboxes are restored": (one) => one.service.restoresMailboxes(),
  "the mailbox before comes back": (one) => one.service.returnsMailbox(),
  "the log is restored": (one) => one.service.restoresLog(),
  "the log before comes back": (one) => one.service.returnsLog(),
  "a copy of the mailbox before comes late": (one) => one.sends(one.service.late),
  "a live copy arrives": (one) => one.arrives(),
  "a live copy is lost": (one) => one.loses(),
  "the read is asked": (one) => !one.isReadOut && one.openReads < READS_MAX && one.asks(),
  "the read is asked once more": (one) =>
    one.isReadOut &&
    one.openReads < READS_MAX &&
    one.passes(PAUSES_MS[one.openReads - 1] ?? 0) &&
    (one.asks() || true),
  "the read is judged": (one) => one.judges("whole"),
  "the newer read is judged": (one) => one.openReads > 1 && one.judges("whole", -1),
  "the read is judged as far as a copy": (one) => one.judges("waits before a copy"),
  "the read is judged with a wait of thirty days": (one) => one.judges("waits long before a copy"),
  "the read is judged by a server that is behind": (one) => one.judges("behind"),
  "the read is judged with more and no higher number": (one) => one.judges("says more in vain"),
  "the read is answered": (one) => one.answers(0),
  "the newer read is answered": (one) => one.openReads > 1 && one.answers(-1),
  "the answer of the read is lost": (one) => one.losesAnswer(),
  "the host handles the first": (one) => one.says("handled", 0),
  "the host handles the last": (one) => one.says("handled", -1),
  "the host puts off the first": (one) => one.says("not now", 0),
  "the host puts off the last": (one) => one.says("not now", -1),
  "the host can never take the first": (one) => one.says("never", 0),
  "the host is slow from now on": (one) => one.host.slows(),
  "the refusal goes out": (one) => one.refusalGoes(),
  "the refusal is answered": (one) => one.refusalIsAnswered(),
  "the refusal is lost": (one) => one.host.losesRefusals(),
  "the receipt is asked": (one) => one.sendsReceipt(),
  "the receipt reaches the service": (one) => one.receiptReaches(false),
  "the receipt reaches a service that holds the place back": (one) => one.receiptReaches(true),
  "the receipt is answered": (one) => one.receiptIsAnswered(),
  "the receipt is lost": (one) => one.receiptIsLost(),
  "the receipt counts as lost": (one) => one.receiptCountsAsLost(),
  "a late receipt reaches the service": (one) => one.receiptReaches(false, true),
  "a late receipt is answered": (one) => one.receiptIsAnswered(true),
  "a heartbeat is answered": (one) => one.beats(),
  "a heartbeat goes out": (one) => one.beatGoes(),
  "the heartbeat that is out is judged": (one) => one.beatIsJudged(),
  "the heartbeat that is out is answered": (one) => one.beatIsAnswered(0),
  "the newer heartbeat is answered": (one) => one.beatIsAnswered(-1),
  "the connection breaks": (one) => one.breaks(),
  "the rights change": (one) => one.changesRights(),
  "the new connection stands": (one) => one.connects(),
  "the list is lost": (one) => one.losesList(),
  "the list falls": (one) => one.service.losesList(),
  "another program's list is stored first": (one) => one.storesList("another's"),
  "the list is stored": (one) => one.storesList("own"),
  "the list is stored with a gap": (one) => one.storesList("own with a gap"),
  "the gap of the list is saved": (one) => one.savesListGap(),
  "a lost list is stored again": (one) => one.losesList() && one.storesList("own"),
  "five seconds pass": (one) => one.passes(5_000),
  "a day passes": (one) => one.passes(24 * 60 * 60_000),
} satisfies Record<string, (one: MailboxOrder) => boolean>;

export type Event = keyof typeof EVENTS;

export interface Run {
  readonly name: string;
  readonly order: readonly Event[];
}

export const ALL = Object.keys(EVENTS) as Event[];

export const ONWARD: readonly Event[] = [
  "a message is stored",
  "a live copy arrives",
  "the read is asked",
  "the read is judged",
  "the read is answered",
  "the host handles the first",
  "the host handles the last",
  "the receipt is asked",
  "the receipt reaches the service",
  "the receipt is answered",
  "the refusal goes out",
  "the refusal is answered",
  "a heartbeat is answered",
  "the new connection stands",
  "the list is stored",
  "the gap of the list is saved",
];

export const READ: readonly Event[] = [
  "the read is asked",
  "the read is judged",
  "the read is answered",
];

export const RECEIPT: readonly Event[] = [
  "the receipt is asked",
  "the receipt reaches the service",
  "the receipt is answered",
];
