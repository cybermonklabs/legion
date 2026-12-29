import type { SessionListLacks, SessionListResult } from "@legion/contracts/envoy-native";
import {
  decodeProjectRecord,
  encodeProjectRecord,
  fitted,
  type ProjectLoss,
  type ProjectLosses,
  type ProjectRecord,
} from "./project-record";
import { type NewsQueue, queueNews, type SessionNews, type SessionWord } from "./session-news";
import { type ListRights, takeOtherList } from "./session-rights";

const LOSS_KEPT_MS = 72 * 60 * 60_000;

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

function takeLacks(state: SessionProjects, lacks: SessionListLacks | undefined): SessionProjects {
  if (lacks === undefined) return state;
  const named = [...new Set(lacks.projects), ...(lacks.others ? [undefined] : [])];
  const fresh = named
    .filter(
      (project) =>
        !state.record.losses.some((loss) => loss.project === project && loss.until === undefined)
    )
    .map((project) => ({ ...(project === undefined ? {} : { project }), since: state.since }));
  if (fresh.length === 0) return state;
  const losses = [...state.record.losses, ...fresh];
  return { ...state, record: { ...state.record, losses }, isUnsaved: true };
}

/** Takes in what an answer says of the rights of a list and of what was left out, once for each list. */
export function takeListWord<S extends ListLosses>(
  state: S,
  over: string | undefined,
  word: SessionListResult,
  now: number,
  random: () => number
): S {
  if (word.status === "no_list")
    return { ...state, projects: takeLacks(state.projects, word.lacks) };
  if (word.status !== "changed") return state;
  const under = takeOtherList(state.under, word, over, now, random);
  if (under === state.under) return state;
  const next = { ...state, under, projects: takeLacks(state.projects, word.lacks) };
  return word.context_id === under.own?.context_id ? projectsBack(next, now) : next;
}

/** Ends each loss that a list under our own rights has made good. */
export function projectsBack<S extends ListLosses>(state: S, now: number): S {
  const rights = state.under.own?.rights;
  const { record, notices } = state.projects;
  const isBack = ({ project, until }: ProjectLoss): boolean =>
    rights !== undefined &&
    until === undefined &&
    (project === undefined || rights.scope === "all" || rights.projects.includes(project));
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
export function queueListNews<S extends ListLosses>(state: S, part: Partial<SessionNews>): S {
  const { projects } = state;
  if (!projects.isUnsaved) return queueNews(state, part);
  const record = fitted(projects.record);
  return queueNews(
    { ...state, projects: { ...projects, record, isUnsaved: false, notices: [] } },
    {
      ...part,
      projectRecord: encodeProjectRecord(record),
      ...(projects.notices.length === 0 ? {} : { notices: projects.notices }),
    }
  );
}
