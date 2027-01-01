import type {
  CanonicalScope,
  RoleScopeKind,
  SessionListLacks,
} from "@legion/contracts/envoy-native";
import {
  decodeProjectRecord,
  encodeProjectRecord,
  fitted,
  type OpenWord,
  openWords,
  type ProjectLoss,
  type ProjectLosses,
  type ProjectRecord,
} from "./project-record";
import {
  type NewsEntry,
  type NewsQueue,
  queueNews,
  type SessionNews,
  type SessionWord,
} from "./session-news";
import type { HeardList, SessionUnder } from "./session-rights";

const LOSS_KEPT_MS = 72 * 60 * 60_000;

const HOLD_UNNAMED: readonly RoleScopeKind[] = ["all", "person", "public"];

export interface SessionProjects {
  readonly record: ProjectLosses;
  /** @internal The host gives the record back at a start. */
  readonly isKept: boolean;
  readonly isUnsaved: boolean;
  readonly notices: readonly SessionWord[];
  readonly since: number;
  /** @internal The projects of the last rights under which a list was stored, where those name them. */
  readonly last?: readonly string[] | undefined;
  /** @internal The host has heard that these are gone, and gets nothing of them. */
  readonly blocked: ReadonlySet<string>;
  /** @internal The words of dropped pages and copies. Each has blocked its project, and nothing of it is saved. */
  readonly early: readonly OpenWord[];
  /** @internal The open words that were saved before the sign-in that is out for them. */
  readonly asked?: ReadonlySet<string> | undefined;
  /** @internal The open words whose sign-in stands, until a list is stored under it. */
  readonly signed: ReadonlySet<string>;
}

export interface ListLosses extends NewsQueue {
  readonly projects: SessionProjects;
}

export function newProjects(
  projectRecord: ProjectRecord | "none" | "lost" | undefined,
  since: number
): SessionProjects {
  const known =
    projectRecord === undefined || projectRecord === "none" || projectRecord === "lost"
      ? projectRecord
      : decodeProjectRecord(projectRecord);
  const record = typeof known === "object" ? known : { losses: [] };
  return {
    record,
    isKept: known !== undefined,
    isUnsaved: known !== undefined && typeof known !== "object",
    notices: known === "lost" ? [{ kind: "mail-may-be-missing" }] : [],
    since,
    last: record.projects,
    blocked: new Set(
      record.losses.flatMap(({ project, told, until }) =>
        project !== undefined && told && until === undefined ? [project] : []
      )
    ),
    early: [],
    signed: new Set(openWords(record).map(({ id }) => id)),
  };
}

export const namesProjects = ({ scope }: CanonicalScope): boolean => !HOLD_UNNAMED.includes(scope);

export const holds = (rights: CanonicalScope, project: string): boolean =>
  !namesProjects(rights) || rights.projects.includes(project);

/** @internal What is over for 72 hours leaves the record. */
export function recent(record: ProjectLosses, now: number): ProjectLosses {
  const isKept = (at: number | undefined): boolean => at === undefined || at + LOSS_KEPT_MS > now;
  const { words } = record;
  return {
    ...record,
    losses: record.losses.filter(({ until }) => isKept(until)),
    ...(words === undefined
      ? {}
      : { words: words.filter((word) => isKept("closedAt" in word ? word.closedAt : undefined)) }),
  };
}

export function takeLacks<S extends ListLosses>(state: S, lacks: SessionListLacks | undefined): S {
  if (lacks === undefined) return state;
  const { projects } = state;
  const named = [...new Set(lacks.projects), ...(lacks.others ? [undefined] : [])];
  const fresh = named
    .filter(
      (project) =>
        !projects.record.losses.some((loss) => loss.project === project && loss.until === undefined)
    )
    .map((project) => ({ ...(project === undefined ? {} : { project }), since: projects.since }));
  if (fresh.length === 0) return state;
  const losses = [...projects.record.losses, ...fresh];
  const record = { ...projects.record, losses };
  return { ...state, projects: { ...projects, record, isUnsaved: true } };
}

export function takeOtherList<S extends ListLosses>(
  state: S,
  { lacks, context_id, own, heardAt }: HeardList
): S {
  const next = takeLacks(state, lacks);
  return context_id === own?.context_id ? projectsBack(next, own, heardAt) : next;
}

/** @internal The words whose sign-in is still to say how their project stands. */
export const unsettled = ({ early, record }: SessionProjects): readonly OpenWord[] => [
  ...openWords(record),
  ...early,
];

export function projectsBack<S extends ListLosses>(
  state: S,
  own: SessionUnder | undefined,
  now: number
): S {
  const rights = own?.rights;
  const { record, notices } = state.projects;
  const open = new Set(unsettled(state.projects).map(({ project }) => project));
  const isBack = ({ project, until }: ProjectLoss): boolean =>
    rights !== undefined &&
    until === undefined &&
    (project === undefined || (holds(rights, project) && !open.has(project)));
  const back = record.losses.filter(isBack);
  if (back.length === 0) return state;
  const kept = recent(record, now);
  const losses = kept.losses.map((loss) => (isBack(loss) ? { ...loss, until: now } : loss));
  return {
    ...state,
    projects: {
      ...state.projects,
      record: { ...kept, losses },
      isUnsaved: true,
      notices: [
        ...notices,
        ...back.map(({ project, since }) =>
          project === undefined
            ? { kind: "mail-may-be-missing" as const, since, until: now }
            : { kind: "project-back" as const, project, since, until: now }
        ),
      ],
    },
  };
}

export function queueListNews<S extends ListLosses>(
  state: S,
  part: Partial<SessionNews>,
  gate: Pick<NewsEntry, "holds" | "endsAsk">
): S {
  const { projects } = state;
  if (!projects.isUnsaved) return queueNews(state, part, gate);
  const record = fitted(projects.record);
  return queueNews(
    { ...state, projects: { ...projects, record, isUnsaved: false, notices: [] } },
    {
      ...part,
      projectRecord: encodeProjectRecord(record),
      ...(projects.notices.length === 0 ? {} : { notices: projects.notices }),
    },
    gate
  );
}
