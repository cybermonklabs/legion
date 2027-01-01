import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "an older try that names another mailbox leads the library there",
    start: "reads without an answer beside a place that is answered lower",
    order: "mail is answered → the mailboxes are restored → all is healed",
  },
  {
    name: "the read after a recovery waits out no pause of an older try",
    start: "reads without an answer beside a place that is answered lower",
    order: "the newest list in both are restored → mail is answered from behind → all is healed",
  },
  {
    name: "a lower answered place is never named as the library's own",
    start: "a sign-in beside all else",
    order:
      "receipt is answered late → a copy is stored, and its live copy is lost → a copy comes live → mail is answered with more → receipt gets its late answer → a new connection takes the place of the old one → all is healed",
  },
  {
    name: "a gap goes at once where the host puts off a copy from before the connection",
    start: "a handled copy beside two open ones",
    order:
      "a new connection takes the place of the old one → another program ends a topic → the newest list in both are restored → mail is answered from behind → the host puts off the newest → all is healed",
  },
  {
    name: "a copy that was put off before a move waits out its 5 seconds in the next mailbox",
    start: "a page half given",
    order:
      "the host refuses the oldest → the mailboxes are restored → the host puts off the newest → all is healed",
  },
  {
    name: "the first live copy of a mailbox names another log, and a later heartbeat's removal counts",
    start: "the first page on its way",
    order:
      "the host changes a topic → the log are restored → another program follows a topic → a copy comes live → the service takes a topic off → heartbeat is answered → all is healed",
  },
  {
    name: "a live copy of another log begins the sign-in while the host is asked for its topics",
    start: "a lower list with its fan-out row",
    order: "the log and the records are restored → a copy comes live → all is healed",
  },
  {
    name: "a page from before the recovery's sign-in owes no receipt",
    start: "a full row",
    order:
      "a message gets a second number → the host puts off the oldest → the newest list in both are restored → another program has handled a copy → the host changes another topic → list is answered late, and its topics have to wait → all is healed",
  },
  {
    name: "a doubt about the present mailbox ends no page wait",
    start: "a full row",
    order:
      "heartbeat is answered late → the mailboxes are restored → a handled message gets a second number → mail is answered with a wait → heartbeat gets its late answer → all is healed",
  },
  {
    name: "first-page tries that name different mailboxes allow a fresh unnumbered read",
    start: "the first page on its way",
    order:
      "heartbeat is answered → the mailboxes are restored → a copy is stored, and its live copy is lost → time passes → mail gets its late answer → all is healed",
  },
  {
    name: "a follow after list adoption holds back no earlier difference notice",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → the rights shrink → another program has stored a list → another program ends a topic → a connection stands → list is answered, and its topics have to wait → the host changes another topic → all is healed",
  },
  {
    name: "the end waits when a page from the start takes the answered place back",
    start: "a long wait beside a later try",
    order:
      "a new connection takes the place of the old one → a handled message gets a second number → the newest list in both are restored → mail is answered with a wait → the host ends the session → the connection breaks → the host puts off the oldest → all is healed",
  },
  {
    name: "a message that the host has put off stands still from its first call on",
    start: "an ask for the list beside all else",
    order:
      "the rights shrink → the host puts off the oldest → a connection stands → time passes → all is healed",
  },
  {
    name: "a page that was dropped still leaves the place that its own receipt has to confirm",
    start: "a page half given",
    order:
      "the newest list in both are restored → the host puts off the newest → the connection breaks → all is healed",
  },
  {
    name: "an earlier confirmation leaves a later copy's receipt owed",
    start: "idle",
    order:
      "a message gets a second number → the mailboxes are restored → heartbeat is answered → the host ends the session → mail is answered → a new connection takes the place of the old one → all is healed",
  },
  {
    name: "a copy put off before the first page comes again by the page of a new read",
    start: "just connected",
    order: "the host puts off the oldest → all is healed",
  },
  {
    name: "a gap on a page from before the reading began anew waits for the next page",
    start: "just connected",
    order: "the records are restored → the host puts off the oldest → all is healed",
  },
  {
    name: "a receipt waits for the first page after the reading began anew",
    start: "a full row",
    order:
      "a new connection takes the place of the old one → the host puts off the newest → all is healed",
  },
  {
    name: "the page of a read from the start sets the number below a live copy that came while it was out",
    start: "a late first page beside a newer try",
    order:
      "mail is answered → receipt is answered → mail gets its late answer → a message gets a second number → mail is answered from behind → all is healed",
  },
  {
    name: "a handled message that a dropped page shows under a new number may be given once more",
    start: "a mailbox that stands again behind mail from before the connection",
    order: "a message gets a second number → the host puts off the newest → all is healed",
  },
  {
    name: "an empty page ends no standstill while the read of a recovery is owed, and neither does a new connection",
    start: "an ask for the list beside a whole one",
    order:
      "the host handles the oldest → mail gets its late answer → a new connection takes the place of the old one → time passes",
  },
  {
    name: "a heartbeat that names the new log leaves the sign-in that is out for it in force",
    start: "a whole list beside all else",
    order:
      "list is answered → the log and the records are restored → an older mail is answered → a copy of another project is stored → heartbeat is answered → all is healed",
  },
  {
    name: "a message that the host has refused owes no read, though a late page has shown it",
    start: "reads without an answer beside a place that is answered lower",
    order: "mail is answered → the host refuses the oldest → all is healed",
  },
  {
    name: "a message that only a late first page has shown holds the place while a receipt is out",
    start: "a late first page beside a newer try",
    order: "mail is answered → mail gets its late answer → all is healed",
  },
  {
    name: "a message that only a late first page has shown holds the place after its receipt was answered",
    start: "a late first page beside a newer try",
    order: "mail is answered → receipt is answered → mail gets its late answer → all is healed",
  },
  {
    name: "rule 11: the next receipt goes at once after the answer to an older try of the one before, though the newest try has an answer that cannot be read",
    start: "a whole list beside all else",
    order:
      "list is refused as malformed → receipt hears of the mailbox that it names → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
