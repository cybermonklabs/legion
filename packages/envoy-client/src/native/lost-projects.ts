import type {
  CanonicalScope,
  SessionListBase,
  SessionMailCopy,
} from "@legion/contracts/envoy-native";
import {
  decodeProjectRecord,
  type OpenWord,
  openWords,
  type ProjectLoss,
  type ProjectRecord,
} from "./project-record";
import {
  holds,
  type ListLosses,
  namesProjects,
  queueListNews,
  recent,
  type SessionProjects,
  unsettled,
} from "./session-projects";

export type RemovalCopy = Extract<SessionMailCopy, { readonly kind: "project_removed" }>;

interface UnderList extends ListLosses {
  readonly firstList?: SessionListBase;
}

/** @internal Nothing of this project goes to the host, until rights that were asked for after its loss name it. */
export const isBlocked = ({ blocked }: SessionProjects, project: string): boolean =>
  blocked.has(project);

/** @internal A sign-in is still to say how the loss of a project stands. A read after it brings what is left out until then. */
export const isLossOpen = (projects: SessionProjects): boolean => unsettled(projects).length > 0;

export const knows = ({ record: { words = [] } }: SessionProjects, id: string): boolean =>
  words.some((word) => word.id === id);

const isOpenLossOf =
  (project: string) =>
  (loss: ProjectLoss): boolean =>
    loss.project === project && loss.until === undefined;

function lose(projects: SessionProjects, project: string, at: number): SessionProjects {
  const { record, blocked, notices } = projects;
  const open = record.losses.find(isOpenLossOf(project));
  const since = Math.min(at, open?.since ?? at);
  const loss = { ...open, project, since, told: true as const };
  return {
    ...projects,
    record: { ...record, losses: [...record.losses.filter((one) => one !== open), loss] },
    isUnsaved: true,
    blocked: new Set([...blocked, project]),
    notices: open?.told ? notices : [...notices, { kind: "project-lost", project, since }],
  };
}

/** @internal An interval that begins no earlier than the word is a later part of the same loss. */
function comesBack(
  projects: SessionProjects,
  project: string,
  at: number,
  until: number
): SessionProjects {
  const { record, notices } = projects;
  const isPart = (loss: ProjectLoss): boolean =>
    loss.project === project && (loss.until === undefined || loss.since >= at);
  const since = Math.min(at, ...record.losses.filter(isPart).map((loss) => loss.since));
  const rest = record.losses.filter((loss) => !isPart(loss));
  return {
    ...projects,
    record: { ...record, losses: [...rest, { project, since, until }] },
    isUnsaved: true,
    blocked: new Set([...projects.blocked].filter((one) => one !== project)),
    notices: [...notices, { kind: "project-back", project, since, until }],
  };
}

function takeWord(projects: SessionProjects, word: OpenWord, isAbove: boolean): SessionProjects {
  const next = isAbove ? lose(projects, word.project, word.since) : projects;
  const { words = [] } = next.record;
  return { ...next, isUnsaved: true, record: { ...next.record, words: [...words, word] } };
}

/** @internal A word that is not `isInTurn` came in a page that counts for nothing, so only what cannot wait is done for it. */
export function hearWords<S extends UnderList>(
  state: S,
  copies: readonly RemovalCopy[],
  isInTurn: boolean
): S {
  const { firstList } = state;
  let { projects } = state;
  for (const { message_id: id, origin_project: project, first_at: since, ...copy } of copies) {
    const isAbove = copy.log_id === firstList?.log_id && copy.log_seq > firstList.list_seq;
    const isEarly = projects.early.some((one) => one.id === id);
    const word = { id, project, since };
    if (knows(projects, id)) continue;
    if (isInTurn) projects = takeWord(projects, word, isAbove || isEarly);
    else if (isAbove && !isEarly)
      projects = {
        ...projects,
        early: [...projects.early, word],
        blocked: new Set([...projects.blocked, project]),
      };
  }
  if (projects === state.projects) return state;
  const next = { ...state, projects };
  return isInTurn ? queueListNews(next, {}, {}) : next;
}

/** @internal The first page is read to its end. An early word that it has not brought again counts all the same. */
export function takeEarly<S extends ListLosses>(state: S): S {
  const { early } = state.projects;
  if (early.length === 0) return state;
  const fresh = early.filter(({ id }) => !knows(state.projects, id));
  const before: SessionProjects = { ...state.projects, early: [] };
  const projects = fresh.reduce((all, word) => takeWord(all, word, true), before);
  return fresh.length === 0
    ? { ...state, projects }
    : queueListNews({ ...state, projects }, {}, {});
}

export function standUnderRights(
  projects: SessionProjects,
  rights: CanonicalScope,
  areNew: boolean
): SessionProjects {
  const early = areNew ? [] : projects.early;
  const held = new Set(unsettled({ ...projects, early }).map(({ project }) => project));
  const blocked = new Set([
    ...[...projects.blocked].filter((one) => !holds(rights, one) || held.has(one)),
    ...lacking(projects, rights),
  ]);
  const isUntimed = [...projects.blocked].some(
    (one) =>
      !projects.isKept && !blocked.has(one) && !projects.record.losses.some(isOpenLossOf(one))
  );
  return {
    ...projects,
    early,
    blocked,
    ...(isUntimed
      ? { isUnsaved: true, notices: [...projects.notices, { kind: "mail-may-be-missing" }] }
      : {}),
  };
}

const lacking = ({ last = [] }: SessionProjects, rights: CanonicalScope): readonly string[] =>
  last.filter((project) => !holds(rights, project));

const savedProjects = (saved: ProjectRecord | undefined) => {
  const record = saved === undefined ? "lost" : decodeProjectRecord(saved);
  return record === "lost" ? undefined : record;
};

/** @internal Whether the session of this record had the project by its name, also where it has lost it. */
export function hadByName(saved: ProjectRecord | undefined, project: string): boolean {
  const record = savedProjects(saved);
  if (record === undefined) return false;
  return record.projects?.includes(project) === true || record.losses.some(isOpenLossOf(project));
}

/** @internal Whether a session has lost this project since its record was saved, or since an earlier session had it by name. */
export function hasLost(
  saved: ProjectRecord | undefined,
  rights: CanonicalScope | undefined,
  project: string,
  wasNamed: boolean
): boolean {
  if (rights !== undefined && namesProjects(rights))
    return !holds(rights, project) && (wasNamed || hadByName(saved, project));
  const record = savedProjects(saved);
  if (record === undefined) return false;
  const isOpen = record.losses.some(isOpenLossOf(project));
  return isOpen || (wasNamed && record.projects?.includes(project) === false);
}

const isSame = (one: readonly string[] | undefined, other: readonly string[] | undefined) =>
  JSON.stringify(one) === JSON.stringify(other);

/** @internal A list is stored under these rights. */
export function keepRights(
  projects: SessionProjects,
  rights: CanonicalScope,
  now: number
): SessionProjects {
  const last = namesProjects(rights) ? rights.projects : undefined;
  if (!projects.isKept) return { ...projects, last };
  const words = openWords(projects.record);
  const lostAt = (project: string): number =>
    Math.min(now, ...words.filter((word) => word.project === project).map(({ since }) => since));
  const next = lacking(projects, rights).reduce(
    (all, one) => lose(all, one, lostAt(one)),
    projects
  );
  if (isSame(next.record.projects, last)) return { ...next, last };
  const { projects: _before, ...record } = next.record;
  return {
    ...next,
    last,
    isUnsaved: true,
    record: last === undefined ? record : { ...record, projects: last },
  };
}

/** @internal A list is stored that went out under a token from after the save of these words. A word waits on beside a newer one of its
 * project, whose own sign-in says how that stands. */
export function settleWords(
  projects: SessionProjects,
  rights: CanonicalScope,
  now: number
): SessionProjects {
  const open = unsettled(projects);
  const later = new Set(
    open.filter(({ id }) => !projects.signed.has(id)).map((one) => one.project)
  );
  const due = open.filter(({ project }) => !later.has(project));
  if (due.length === 0) return projects;
  const ids = new Set(due.map(({ id }) => id));
  const record = recent(projects.record, now);
  const words = record.words?.map((word) =>
    ids.has(word.id) ? { id: word.id, closedAt: now } : word
  );
  const starts = new Map<string, number>();
  for (const { project, since } of due)
    starts.set(project, Math.min(since, starts.get(project) ?? since));
  const settled: SessionProjects = {
    ...projects,
    record: { ...record, ...(words === undefined ? {} : { words }) },
    isUnsaved: true,
    signed: new Set([...projects.signed].filter((id) => !ids.has(id))),
  };
  return [...starts].reduce(
    (all, [project, since]) =>
      holds(rights, project) ? comesBack(all, project, since, now) : lose(all, project, since),
    settled
  );
}

export const isRecordSaving = ({ news, projects }: ListLosses): boolean =>
  projects.isUnsaved || news.some(({ news }) => news.projectRecord !== undefined);

/** @internal The open words that wait for a sign-in. Each is saved first, so that a crash leaves it open. */
export function wordsToAsk(state: ListLosses): readonly string[] {
  const { projects } = state;
  if (isRecordSaving(state) || projects.asked !== undefined) return [];
  return openWords(projects.record)
    .map(({ id }) => id)
    .filter((id) => !projects.signed.has(id));
}

export const askForWords = (
  projects: SessionProjects,
  ids: readonly string[]
): SessionProjects => ({
  ...projects,
  asked: new Set(ids),
});

export const signedForWords = ({ asked, ...projects }: SessionProjects): SessionProjects => ({
  ...projects,
  signed: new Set([...projects.signed, ...(asked ?? [])]),
});
