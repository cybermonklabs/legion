import { z } from "zod";
import { grouped } from "./grouped.ts";

export const PROGRAMS = ["omp", "claude", "codex", "other", "unknown"] as const;
export type Program = (typeof PROGRAMS)[number];

export const LISTS = ["attached", "without", "with", "none"] as const;
export type List = (typeof LISTS)[number];

const Session = z.object({
  session_id: z.string().min(1),
  plugin: z.string().optional(),
  plugin_version: z.string().optional(),
  last_seen: z.number().optional(),
  state: z.string().default("live"),
  host_rules: z.array(z.string()).nullish(),
});
const SessionList = z.union([z.array(Session), z.object({ sessions: z.array(Session) })]);

export type ListedSession = z.infer<typeof Session>;

export interface SessionStanding {
  readonly list: List;
  readonly program: Program;
  readonly live: boolean;
  readonly rules: boolean;
  readonly rulesLoadedSince: boolean;
}

export const READS_COMMENTS = ["yes", "no", "unknown"] as const;

export interface PluginAtSend {
  readonly plugin: string | null;
  readonly readsComments: (typeof READS_COMMENTS)[number];
}

export interface SessionLists {
  find(sessionId: string, format: string | undefined): SessionStanding;
  programSeen(sessionId: string, format: string | undefined): Program;
  pluginAt(sessionId: string, sentAt: string): PluginAtSend;
}

interface PluginRelease {
  readonly program: Program;
  readonly readsCommentsFrom: string;
  readonly inTheRepository: string;
}

const PLUGINS: Readonly<Record<string, PluginRelease>> = {
  "@sjawhar/pi-envoy": {
    program: "omp",
    readsCommentsFrom: "33.6.0",
    inTheRepository: "16.12.1",
  },
  "@sjawhar/claude-envoy": {
    program: "claude",
    readsCommentsFrom: "18.6.0",
    inTheRepository: "1.0.0",
  },
  "@sjawhar/codex-envoy": {
    program: "codex",
    readsCommentsFrom: "18.6.0",
    inTheRepository: "1.0.0",
  },
};

const hasRules = (session: ListedSession | undefined): boolean =>
  session?.host_rules?.includes("comment-once") === true;

function programOf(plugin: string | undefined, format: string | undefined): Program {
  if (plugin !== undefined && plugin !== "") return PLUGINS[plugin]?.program ?? "other";
  return PROGRAMS.find((program) => program === format) ?? "unknown";
}

function readsComments({
  plugin = "",
  plugin_version: version = "",
}: ListedSession): PluginAtSend["readsComments"] {
  const release = PLUGINS[plugin];
  if (
    release === undefined ||
    version === release.inTheRepository ||
    !/^\d+\.\d+\.\d+$/.test(version)
  ) {
    return "unknown";
  }
  return Bun.semver.order(version, release.readsCommentsFrom) >= 0 ? "yes" : "no";
}

export function parseSessionList(text: string): ListedSession[] {
  const read = SessionList.safeParse(JSON.parse(text));
  if (!read.success) throw new Error("the file holds no session list of a hub");
  return Array.isArray(read.data) ? read.data : read.data.sessions;
}

export function sessionLists(
  attached: readonly ListedSession[],
  now: readonly ListedSession[],
  saved: readonly ListedSession[] = []
): SessionLists {
  const before = new Map(attached.map((session) => [session.session_id, session]));
  const current = new Map(now.map((session) => [session.session_id, session]));
  const seen = grouped(
    [...attached, ...saved, ...now]
      .flatMap((session) =>
        session.last_seen === undefined ? [] : [{ ...session, at: session.last_seen }]
      )
      .sort((left, right) => left.at - right.at),
    (session) => session.session_id
  );
  return {
    find(sessionId, format) {
      const then = before.get(sessionId);
      const listed = current.get(sessionId);
      const onAttached = then !== undefined && !hasRules(then);
      const rules = hasRules(listed) || (listed === undefined && hasRules(then));
      const list = onAttached ? "attached" : rules ? "with" : listed ? "without" : "none";
      return {
        list,
        program: programOf(listed?.plugin ?? then?.plugin, format),
        live: listed?.state === "live",
        rules: rules && !onAttached,
        rulesLoadedSince: rules && onAttached,
      };
    },
    programSeen: (sessionId, format) => programOf(seen.get(sessionId)?.at(-1)?.plugin, format),
    pluginAt(sessionId, sentAt) {
      const sightings = seen.get(sessionId) ?? [];
      const last = sightings.filter(({ at }) => at <= Date.parse(sentAt)).at(-1);
      if (last === undefined) return { plugin: null, readsComments: "unknown" };
      const next = sightings.find(({ at }) => at > Date.parse(sentAt));
      const reads = readsComments(last);
      const stayedOlder = next !== undefined && readsComments(next) === "no";
      return {
        plugin: [last.plugin, last.plugin_version].filter(Boolean).join(" "),
        readsComments: reads === "no" && !stayedOlder ? "unknown" : reads,
      };
    },
  };
}
