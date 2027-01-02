import { useEffect, useState } from "react";

import type { DraftParties, draftParties, partyMentionSpan } from "./draft-party-markdown";
import { partyReferenceCandidates } from "./party-references";

export interface DraftPartyReader {
  readonly draftParties: typeof draftParties;
  readonly partyMentionSpan: typeof partyMentionSpan;
}

export const NO_DRAFT_PARTIES: DraftParties = { named: false, targets: [] };

let readyReader: DraftPartyReader | undefined;
let loadingReader: Promise<DraftPartyReader> | undefined;

// RED CONTROL (scratch only, INFRA-7964): the reader's load ends 300 ms late, and each box waits for
// its own load, so the lines of the agents that the words name are drawn after the paste returns.
export function loadDraftParties(): Promise<DraftPartyReader> {
  loadingReader ??= import("./draft-party-markdown").then(
    (reader) => {
      readyReader = reader;
      return reader;
    },
    (error: unknown) => {
      loadingReader = undefined;
      throw error;
    }
  );
  return loadingReader.then(
    (reader) => new Promise<DraftPartyReader>((done) => setTimeout(() => done(reader), 300))
  );
}

export function loadedDraftPartyReader(): DraftPartyReader | undefined {
  return readyReader;
}

export function useDraftPartyReader(needed: boolean): DraftPartyReader | undefined {
  const [ready, setReady] = useState(false);
  const reader = ready ? readyReader : undefined;
  useEffect(() => {
    if (!needed || reader !== undefined) return;
    let mounted = true;
    void loadDraftParties().then(
      () => {
        if (mounted) setReady(true);
      },
      () => undefined
    );
    return () => {
      mounted = false;
    };
  }, [needed]);
  return reader;
}

export function readDraftParties(
  body: string,
  reader: DraftPartyReader | undefined,
  candidates = partyReferenceCandidates(body)
): DraftParties | undefined {
  return candidates.length === 0 ? NO_DRAFT_PARTIES : reader?.draftParties(body, candidates);
}
