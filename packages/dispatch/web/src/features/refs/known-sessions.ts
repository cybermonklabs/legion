import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type ReadContext, readContext, readingAs, sharedRead } from "../../api/read-purpose";

export interface KnownSessionAnswer {
  readonly known: boolean;
  readonly title: string | undefined;
}

interface Waiting {
  readonly context: ReadContext;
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
    const context = sharedRead(
      chunk.flatMap((id) => (taken.get(id) ?? []).map((waiting) => waiting.context))
    );
    readingAs(context, () => api.getKnownSessions(chunk)).then(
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
  const waiting = { context: readContext(), reject, resolve };
  const list = batch.get(session);
  if (list === undefined) {
    batch.set(session, [waiting]);
  } else {
    list.push(waiting);
  }
  return promise;
}

export const knownSessionQuery = (session: string | undefined) =>
  queryOptions({
    queryKey: ["known-session", session],
    queryFn: () => readKnownSession(session ?? ""),
    staleTime: Number.POSITIVE_INFINITY,
  });
