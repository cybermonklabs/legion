export const TRANSCRIPT_SOURCES_LIMITS = { sessions: 100, sessionChars: 200 } as const;

export type TranscriptSources =
  | { readonly kind: "none" }
  | { readonly kind: "sessions"; readonly sessions: readonly string[] }
  | { readonly kind: "incomplete"; readonly sessions: readonly string[] };

export const UNKNOWN_TRANSCRIPT_SOURCES: TranscriptSources = { kind: "incomplete", sessions: [] };

export function transcriptSources(
  nearestFirst: Iterable<string>,
  complete: boolean
): TranscriptSources {
  const sessions = new Set<string>();
  let whole = complete;
  for (const id of nearestFirst) {
    if (sessions.has(id)) continue;
    if (
      id === "" ||
      id.length > TRANSCRIPT_SOURCES_LIMITS.sessionChars ||
      sessions.size === TRANSCRIPT_SOURCES_LIMITS.sessions
    ) {
      whole = false;
      continue;
    }
    sessions.add(id);
  }
  if (!whole) return { kind: "incomplete", sessions: [...sessions] };
  return sessions.size === 0 ? { kind: "none" } : { kind: "sessions", sessions: [...sessions] };
}
