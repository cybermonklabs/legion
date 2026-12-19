import { createContext } from "react";

/**
 * Whether the drawn references under it hold their reads: false, the default, on every surface
 * but the cards of a long list that the reader is far from. A list of a thousand cards draws a
 * reference for every one its cards name, and each reference reads its target as it mounts: on
 * the largest issue's Conversation, every one of them would read on open, for cards the reader has
 * not scrolled to, and their fetches and answers would hold the page.
 *
 * Held readers keep their observers unsubscribed (`subscribed: false`): they read the cache at
 * render without asking or following cache changes. A cached target is named; an unread target
 * stays pending, never missing. Shared queries therefore notify no far-off cards. Polling stays
 * off, a held agent registry reader puts no session or role in the page's set
 * (`useAgentRegistry`), and bodies replace picture portals, and every reference portal but a
 * session's or a role's, with their words (`useHeldMarkdown`): a party's reference draws the name
 * the client holds for it.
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
