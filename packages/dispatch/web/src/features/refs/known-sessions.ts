import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";

export interface KnownSessionAnswer {
  readonly known: boolean;
  readonly title: string | undefined;
}

interface Waiting {
  readonly resolve: (answer: KnownSessionAnswer) => void;
  readonly reject: (error: unknown) => void;
}

let batch: Map<string, Waiting[]> | undefined;
let sending: ReturnType<typeof setTimeout> | undefined;

export function resetKnownSessions(): void {
  clearTimeout(sending);
  batch = undefined;
}

function flush(): void {
  const taken = batch;
  batch = undefined;
  if (taken === undefined) {
    return;
  }
  const ids = [...taken.keys()];
  for (let at = 0; at < ids.length; at += KNOWN_SESSIONS_MAX) {
    const chunk = ids.slice(at, at + KNOWN_SESSIONS_MAX);
    api.getKnownSessions(chunk).then(
      (answer) => {
        const found = new Map(
          (answer.sessions ?? []).map((session) => [session.session_id, session])
        );
        for (const id of chunk) {
          const session = found.get(id);
          const reply = { known: session !== undefined, title: session?.title ?? undefined };
          for (const waiting of taken.get(id) ?? []) waiting.resolve(reply);
        }
      },
      (error: unknown) => {
        for (const id of chunk) {
          for (const waiting of taken.get(id) ?? []) waiting.reject(error);
        }
      }
    );
  }
}

function readKnownSession(session: string): Promise<KnownSessionAnswer> {
  if (!referenceTargetFits(session)) {
    return Promise.resolve({ known: false, title: undefined });
  }
  if (batch === undefined) {
    batch = new Map();
    sending = setTimeout(flush, 0);
  }
  const { promise, reject, resolve } = Promise.withResolvers<KnownSessionAnswer>();
  const list = batch.get(session);
  if (list === undefined) {
    batch.set(session, [{ reject, resolve }]);
  } else {
    list.push({ reject, resolve });
  }
  return promise;
}

export const knownSessionQuery = (session: string | undefined) =>
  queryOptions({
    queryKey: ["known-session", session],
    queryFn: () => readKnownSession(session ?? ""),
    staleTime: Number.POSITIVE_INFINITY,
  });
