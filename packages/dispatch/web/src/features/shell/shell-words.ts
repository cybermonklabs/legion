import { changeCount } from "../writes/write-words";

export const CONNECTION_ERROR_HEADING = "Couldn't reach Dispatch.";
export const LOADING_NAV_LABEL = "Loading navigation";
export const LOADING_DISPATCH_LABEL = "Loading Dispatch";
export const RECONNECTING_TEXT = "Reconnecting…";
export const STUCK_LIVE_TEXT = "Live updates are not reaching this page";
export const RELOAD_TEXT = "Reload";

export function offlineNoticeText(time: string): string {
  return `Offline since ${time}. This page shows what it read before then, and keeps the changes you make in this tab until Dispatch can be reached.`;
}

export const BACK_ONLINE_PREFIX = "Back online: ";
export const BACK_ONLINE_WORDS = {
  sent: (n: number) => `${changeCount(n)} sent`,
  notSaved: (n: number) => `${changeCount(n)} not saved`,
  notConfirmed: (n: number) => `${changeCount(n)} not confirmed yet`,
};

export function backOnlineNoticeText(sent: number, notSaved: number, notConfirmed: number): string {
  const parts: string[] = [];
  if (sent > 0) parts.push(BACK_ONLINE_WORDS.sent(sent));
  if (notSaved > 0) parts.push(BACK_ONLINE_WORDS.notSaved(notSaved));
  if (notConfirmed > 0) parts.push(BACK_ONLINE_WORDS.notConfirmed(notConfirmed));
  return `${BACK_ONLINE_PREFIX}${parts.join(", ")}.`;
}

export const SIGN_OUT_FAILED_TEXT =
  "The sign-out did not go through. You are still signed in, with every change.";
export const SIGN_OUT_STOPPED_NEXT =
  "Every change is still here. Retry ends your session, or finds it ended, and signs you out here.";
export const CHORD_PENDING_SUFFIX = "then…";
export const NEW_VERSION_LABEL = "A new version is available";
export const NEW_VERSION_TEXT = `${NEW_VERSION_LABEL} - Reload to receive all updates`;
export const DISMISS_UPDATE_LABEL = "Dismiss update notice";
export const DISMISS_UPDATE_TEXT = "Dismiss";
export const ERROR_BOUNDARY_HELP =
  "The rest of Dispatch still works. Reloading usually clears it; if it comes back, the message below names the failure.";
export const ERROR_BOUNDARY_RELOAD = "Reload Dispatch";

export function errorBoundaryText(what: string): string {
  return `Something went wrong in ${what}.`;
}

export const DRAFT_NOT_KEPT_REFUSED =
  "This browser refused to keep a draft you have not sent (its storage for this tab is full, or turned off), so the draft is lost if the page reloads. It stays while the page is open.";

export function draftsNotKeptStoreFull(n: number): string {
  return `This tab keeps at most ${n.toLocaleString("en-US")} characters of drafts of one kind for a reload and holds that many already, so a newer draft you have not sent is lost if the page reloads. It stays while the page is open; send or discard an older draft and it is kept.`;
}

export function draftNotKeptTooLong(n: number): string {
  return `A draft you have not sent is longer than ${n.toLocaleString("en-US")} characters, the most this tab keeps of one draft for a reload, so it is lost if the page reloads. It stays while the page is open.`;
}
