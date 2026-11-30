import { lazy } from "react";

import { preloadable } from "../shell/preloadable";

/**
 * The Inbox's code (`Inbox.tsx` and what only it brings in), which loads apart from the entry
 * (dispatch://INFRA-2918, the architect's Option A,
 * dispatch://INFRA-2918/comment/3b27ef90-8e40-469b-973c-59af810c339b): every address evaluates
 * the entry before anything draws, and most draw no Inbox. An address that draws the Inbox as it
 * loads (`inboxAtLoad`) starts its chunks' requests from the page's first byte (the head script's
 * `preloadAtFirstByte`) and its load as the entry runs (main.tsx), so the code is in by the
 * shell's first render; every other page asks for it once its first screen has painted, with the
 * shell's later parts (`features/shell/later-parts.tsx`), for the Inbox drawer.
 */
export const inboxCode = preloadable(() =>
  import("./Inbox").then((module) => ({ default: module.Inbox }))
);

/** The Inbox (`Inbox.tsx`), drawn through its code (`inboxCode`). What draws it draws its own
 *  fallback until that code has settled (`useCodeSettled`), so the Inbox never suspends the
 *  boundary around it, and an Inbox whose code is in draws in the render that asks for it. */
export const Inbox = lazy(inboxCode.load);

/** The label of what a page draws in the Inbox's place until its code has settled: the skeleton
 *  the Inbox itself draws while its reads are out, by another name. */
export const INBOX_CODE_LOADING = "Loading the Inbox";
