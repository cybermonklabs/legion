import type { RoleScopeKind, SessionListLacks } from "@legion/contracts/envoy-native";
import {
  decodeProjectRecord,
  encodeProjectRecord,
  fitted,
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
import { type HeardList, holdOtherList, isForeign, type ListRights } from "./session-rights";

const LOSS_KEPT_MS = 72 * 60 * 60_000;

/** Rights that hold projects without a name for each. `lacks` names only those that the caller may see. */
const HOLD_UNNAMED: readonly RoleScopeKind[] = ["all", "person", "public"];

/**
 * The losses that the library knows. `isUnsaved`: no `save` holds them yet, nor `notices`, which go with them.
 * `since`: from when mail can be missing if an answer names a loss now.
 */
export interface SessionProjects {
  readonly record: ProjectLosses;
  readonly isUnsaved: boolean;
  readonly notices: readonly SessionWord[];
  readonly since: number;
}

interface ListLosses extends NewsQueue {
  readonly under: ListRights;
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
  if (typeof known === "object") return { record: known, isUnsaved: false, notices: [], since };
  return {
    record: { losses: [] },
    isUnsaved: known !== undefined,
    notices: known === "lost" ? [{ kind: "mail-may-be-missing" }] : [],
    since,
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

/** Takes in under which rights a list from elsewhere stands and what it left out. */
export function takeOtherList<S extends ListLosses>(state: S, other: HeardList): S {
  const next = takeLacks({ ...state, under: holdOtherList(state.under, other) }, other.lacks);
  return isForeign(next.under) ? next : projectsBack(next, other.heardAt);
}

/** Ends each loss that a list under our own rights has made good. */
export function projectsBack<S extends ListLosses>(state: S, now: number): S {
  const rights = state.under.own?.rights;
  const { record, notices } = state.projects;
  const isBack = ({ project, until }: ProjectLoss): boolean =>
    rights !== undefined &&
    until === undefined &&
    (project === undefined ||
      HOLD_UNNAMED.includes(rights.scope) ||
      rights.projects.includes(project));
  const back = record.losses.filter(isBack);
  if (back.length === 0) return state;
  const losses = record.losses
    .filter(({ until }) => until === undefined || until + LOSS_KEPT_MS > now)
    .map((loss) => (isBack(loss) ? { ...loss, until: now } : loss));
  return {
    ...state,
    projects: {
      ...state.projects,
      record: { ...record, losses },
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

/** Queues the news of a list, with what no `save` holds yet of the losses. */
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
