import { type Location, useLocation } from "react-router-dom";

/**
 * The following of the address: one value for each time an address is followed, which the stage,
 * each view's slot and the outline decide what an address lands on by, once each. It is the
 * location's key together with its address. The router gives each entry it makes a key of its
 * own, but every entry the browser makes - a load, a fragment typed in the address bar - the one
 * key "default", so the key alone does not tell two such followings apart. At an address the page
 * put in place of the one followed it is that following (`ContinuedFollowing`), and so is the
 * landing's act watch; see the module doc of `packages/design/src/components/focus-place.ts`.
 *
 * It is a module of its own so the outline's slot can read it too: the stage imports that slot
 * (`./body`), which could not import the stage back.
 */
export function useFollowing(): string {
  const location = useLocation();
  const continued = continuedAt(location)?.following;
  if (typeof continued === "string") return continued;
  const { hash, key, pathname, search } = location;
  return `${key} ${pathname}${search}${hash}`;
}

/** The following each watch of the reader's acts was started for (`FollowingReaderActsWatch`). */
const actsFollowings = new WeakMap<AbortController, string>();

/** Records that `acts` watches the reader's acts from `following` on (`FollowingReaderActsWatch`). */
export function noteActsFollowing(acts: AbortController, following: string): void {
  actsFollowings.set(acts, following);
}

/** The following `acts` was started for, or undefined for no controller or one no watch began.
 *  A view reads it to tell its own following's controller from the one before it. */
export function actsFollowing(acts: AbortController | undefined): string | undefined {
  return acts === undefined ? undefined : actsFollowings.get(acts);
}

/**
 * The history state of an address the page put in place of the one the reader followed, as the
 * same following (`useFollowing`): the message fallback's record in Threads
 * (`address-target.ts`), and the issue that owns an item the address named under another issue's
 * key, on either issue page (`reader-acts.ts`'s `ContinuedRedirect`). See the module doc of
 * `packages/design/src/components/focus-place.ts`.
 */
export interface ContinuedFollowing {
  readonly continuedFrom: {
    /** The address put in place, its path, search and fragment: at any other address the state
     *  continues nothing. */
    readonly address: string;
    /** The following it goes on with. */
    readonly following: string;
    /** Whether that following's landing had ended before the address was put in place: its
     *  watch (`FollowingReaderActsProvider`) aborted, read as the page replaced the address. */
    readonly expired?: boolean;
  };
}

/** Whether `location` goes on with a following whose landing had ended before the page put its
 *  address in place (`ContinuedFollowing`'s `expired`). */
export function continuesExpiredFollowing(location: Location): boolean {
  return continuedAt(location)?.expired === true;
}

/** What the history state of `location` continues at its own address, or nothing where it
 *  continues nothing there. */
function continuedAt(location: Location): Partial<ContinuedFollowing["continuedFrom"]> | undefined {
  const { hash, pathname, search, state } = location;
  const continued = state?.continuedFrom;
  return continued?.address === `${pathname}${search}${hash}` ? continued : undefined;
}
