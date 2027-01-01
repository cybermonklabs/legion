import type { SessionMail, SessionMailOpening } from "@legion/envoy-client/session-mail";
import { openMail, type Store } from "./readme-session-mail";

export interface OldSession {
  readonly session: string;
  readonly mail: SessionMail;
  /** From here on each further message gets "not now". It resolves once each open call has its answer, and after five seconds in any case. */
  stop(): Promise<void>;
}

export interface NextStore extends Store {
  /** Puts the name first in the `replaced` that `start` gives from now on. */
  replaces(session: string): Promise<void>;
}

export async function clear(
  old: OldSession,
  opening: Omit<SessionMailOpening, "host" | "start">,
  store: NextStore,
  show: (text: string) => Promise<void>
): Promise<SessionMail> {
  await store.replaces(old.session);
  const handledBefore = old
    .stop()
    .then(() => old.mail.end(5_000, "replaced"))
    .then(({ handled }) => handled);
  return openMail(
    opening,
    { ...store, start: () => ({ ...store.start(), handledBefore }) },
    show
  );
}
