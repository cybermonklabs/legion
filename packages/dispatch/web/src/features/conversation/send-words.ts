import type { DeliveryCapability } from "../../api/types";

/**
 * The words a send says of itself - the command that picks its mode, where it goes, and what a
 * stopped one may have done - in a module of their own, apart from the rest of the composer's
 * words (`composer-words.ts`). A send is made by `send-request.ts`, which the held-send store
 * imports: through `composer-words.ts` it would import every sentence the composer says too. So
 * a send imports these alone.
 * Like `composer-words.ts`, this module imports nothing but types, so the issue page's list of
 * words reads them where no component can load (`issue-page/page-words-l.ts`), and so do the
 * composers (`MentionComposer.tsx`).
 */

/** The command, at the start of a body, that sends it in a mode other than the plain one (Send,
 *  unless the session refuses Send: `plainDelivery`). `deliveryPlan` strips it from what goes out,
 *  and the composer names it where it tells the reader how to send in another mode or what a bare
 *  command still needs. */
export const DELIVERY_COMMANDS = { aside: "/aside", btw: "/btw" } as const satisfies Record<
  Exclude<DeliveryCapability, "steer">,
  string
>;

/** The words `ownerWords` and `addressWords` name where a message goes in: the prepositions an
 *  issue or another document is said with, and the words of a direct message, of another
 *  document and of a reply. */
export const ADDRESS_WORDS = {
  direct: "as a direct message",
  document: "another document",
  prepositions: ["for", "to"],
  reply: "as a reply",
} as const;

/** The words of `movedSendNote`, around what the stopped write is (`SEND_KIND_WORDS`' `noun`) and
 *  what it does once it lands (`made`): what it is, before its address; what it may have done
 *  there; and what a send from here does. A draft can move from one kind to the other - a direct
 *  message taken to an issue goes there as a comment - so what a send from here does names no
 *  kind. */
export const MOVED_SEND_WORDS = {
  anew: "Sending from here is a new write. Your text may appear twice.",
  made: (made: string) => `${made} there`,
  what: (noun: string) => `this ${noun}, sent `,
} as const;
