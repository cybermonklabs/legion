import { createContext } from "react";

/**
 * Whether the drawn references under it hold their reads: false, the default, on every surface
 * but the cards of a long list that the reader is far from. A list of a thousand cards draws a
 * reference for every one its cards name, and each reference reads its target as it mounts: the
 * Conversation of LINUX-1301 fired about 2,160 reads on open, all for cards the reader had not
 * scrolled to, and their fetches and answers held the page (dispatch://INFRA-7630).
 *
 * While it is true, every read a drawn reference makes on mount (`reference-target.ts`'s
 * `useReferenceQuery`, `useWholeRouteRead`, `useReferenceHref`), the reads a body's link pass
 * makes (`useTextReferences`), and each card's follow of a query the whole page shares - the
 * project list (`useProjectKeys`), the agent registry (`useAgentRegistry`, under every byline's
 * name), the sign-in check and the owner's unread set (`useMarkThreadRead`, an ask's
 * `AskRecipients` and `useAskAnswerForm`), the issue's subscribers (`AskRecipients`) and the
 * people list (`AskHandOn`) - keep their observer, unsubscribed (TanStack's `subscribed: false`).
 * An unsubscribed observer reads the cache as it renders and asks nothing: a target another
 * reference has read is named, and one nobody has read reads as pending, as a reference whose
 * read is out does, never as missing. It follows no change of the cache until the hold ends,
 * which costs the reader nothing, since the hold is for cards far off the screen; and a thousand
 * held cards add nothing to the observers a shared query notifies. A session or role reference,
 * and a session's name, keep the registry's poll off while they hold (`useRegistryPolling`). A
 * body mounts none of its references' portals and none of its pictures' (`useRenderedMarkdown`),
 * each reference reading as its words.
 *
 * When it turns false the observer subscribes, which asks what a mount asks (`REFERENCE_READ`):
 * a held read starts as a read made after mount does (`useReferenceQuery`), so a target that
 * Dispatch has answered does not exist is not asked again. An observer enabled late would ask
 * again any read that holds no answer, a 404 among them (`shouldFetchOptionally`), which is why
 * the hold is not `enabled: false`.
 *
 * A module of its own, because the project list's reader (`project-keys.ts`) holds to it too, and
 * the reference reads' module (`reference-target.ts`) reaches that reader through the Markdown
 * engine.
 */
export const ReferenceReadsHeld = createContext(false);
