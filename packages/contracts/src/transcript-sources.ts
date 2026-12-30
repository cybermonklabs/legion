/** Bounds of one statement: a chain past either one becomes `incomplete`, never a list that looks whole. */
export const TRANSCRIPT_SOURCES_LIMITS = { sessions: 100, sessionChars: 200 } as const;

/**
 * From which other sessions a session's transcript comes, nearest first.
 * `none`: it began in this session. `sessions`: these are all of them. `incomplete`: these are the
 * known ones and others may be missing, so with no ids the plugin cannot tell.
 * A registration or an answer without a statement comes from a build that makes none, which is
 * none of the three. A list can grow under one session, and the newest statement holds for what a
 * reader already has. A history page of a subagent's record, which was asked for through a
 * `transcriptCursor` or the `earlier` cursor of such a page, is judged by its own statement and by
 * the session's newest one together, and neither replaces the other: only the page's own names a
 * session that the subagent alone consulted.
 */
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
