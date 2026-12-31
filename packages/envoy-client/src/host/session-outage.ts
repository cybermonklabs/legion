import type { NativeClock } from "../native/clock";
import type { RoleName } from "../native/host";
import { digestOfWords } from "./identity";
import type { Notice } from "./records-native";
import { mailSilentWords, movingWords, silentWords } from "./session-mail-words";
import type { PathNotice, TransportPath } from "./transport-path";

const ROLE_SILENCE_WAIT_MS = 90_000;
const MAIL_MOVES_AFTER_MS = 150_000;
const OUTAGE = "outage:";
const OUTAGE_ID = /^outage:(silent|over):([^:]*):(.*)$/s;
const REFUSAL_ID = /^outage:refused:([^:]*):([^:]*):/;
const SESSION = "";

export type ToldSilences = Set<"path" | "presence" | "mail" | "refusal">;

export interface SessionOutage {
  silent(side: "presence" | "mail", since: number): void;
  answers(side: "presence" | "mail"): void;
  refused(side: "path" | "refusal", text: string): void;
  mailFlows(): void;
  roleSilent(role: RoleName, since: number): boolean;
  roleAnswers(role: RoleName): void;
  roleHeld(role: RoleName): void;
  roleGone(role: RoleName): void;
  roleRefused(role: RoleName): void;
  releaseRole(role: RoleName): void;
  claimRole(role: RoleName): void;
  tellPath(notice: PathNotice): void;
  connectionOf(path: TransportPath): (isUp: boolean) => void;
  libraryStopped(): void;
  resume(noticeIds: readonly string[]): void;
}

interface Line {
  readonly key: string;
  readonly settled: Promise<boolean>;
  isShown?: boolean;
}

interface RoleSilence {
  readonly role: string;
  readonly since: number;
  line: Line | undefined;
  cancel?: () => void;
}

export const roleKey = ({ role, project }: RoleName): string => JSON.stringify([project, role]);

export const isOutageNotice = (id: string): boolean => id.startsWith(OUTAGE);

const endId = (outage: string, key: string): string => `${OUTAGE}over:${outage}:${key}`;

function owedEnds(noticeIds: Iterable<string>): ReadonlyMap<string, string> {
  const open = new Map<string, readonly string[]>();
  for (const id of noticeIds) {
    const [, phase, outage, key] = OUTAGE_ID.exec(id) ?? [];
    if (outage === undefined || key === undefined) continue;
    const told = open.get(key) ?? [];
    open.set(key, phase === "silent" ? [...told, outage] : told.slice(told.indexOf(outage) + 1));
  }
  const owed = new Map<string, string>();
  for (const [key, told] of open) {
    const newest = told.at(-1);
    if (newest !== undefined) owed.set(key, newest);
  }
  return owed;
}

export function owedEndIds(noticeIds: Iterable<string>): readonly string[] {
  return [...owedEnds(noticeIds)].map(([key, outage]) => endId(outage, key));
}

function openRefusals(noticeIds: readonly string[]): ReadonlyMap<string, string> {
  const outage = owedEnds(noticeIds).get(SESSION);
  const open = new Map<string, string>();
  for (const id of noticeIds) {
    const [, refused, words] = REFUSAL_ID.exec(id) ?? [];
    if (outage !== undefined && refused === outage && words !== undefined) open.set(id, words);
  }
  return open;
}

export function openRefusalIds(noticeIds: readonly string[]): readonly string[] {
  return [...openRefusals(noticeIds).keys()];
}

export function createToldSilences(): (sessionId: string) => ToldSilences {
  const all = new Map<string, ToldSilences>();
  return (sessionId) => {
    const known = all.get(sessionId) ?? new Set();
    all.set(sessionId, known);
    return known;
  };
}

export function createSessionOutage({
  clock,
  note,
  save,
  told,
}: {
  readonly clock: NativeClock;
  readonly note: (text: string, line?: { readonly id?: string | undefined }) => Promise<boolean>;
  readonly save: (notices: readonly Notice[]) => Promise<boolean>;
  readonly told: ToldSilences;
}): SessionOutage {
  const silentRoles = new Map<string, RoleSilence>();
  const givenUpRoles = new Map<string, "released" | "claimed" | Line>();
  const lostRoles = new Set<string>();
  const owed = new Map<string, string>();
  const refusals = new Set<string>();
  const untoldEnds = new Map<string, string>();
  let opening: Line | undefined;
  let waitingEnds: Promise<void> | undefined;
  let isMailLeftBehind = told.has("mail");
  let cancelMoving: (() => void) | undefined;

  const begun = (key: string, text: string): Notice => {
    const outage = crypto.randomUUID();
    owed.set(key, outage);
    return { id: `${OUTAGE}silent:${outage}:${key}`, text };
  };
  const refusal = (words: string, text: string): Notice => ({
    id: `${OUTAGE}refused:${owed.get(SESSION)}:${words}:${crypto.randomUUID()}`,
    text,
  });
  const tell = async (notices: readonly Notice[], text: string, id?: string): Promise<boolean> =>
    (await save(notices)) && note(text, { id });
  const tellFirst = (key: string, text: string, words?: string): Promise<boolean> => {
    const first = begun(key, text);
    if (words === undefined) return tell([first], text);
    const refused = refusal(words, text);
    return tell([first, refused], text, refused.id);
  };
  const tellFurther = (text: string, words: string): Promise<boolean> => {
    const refused = refusal(words, text);
    return tell([refused], text, refused.id);
  };
  const over = (key: string, text: string): readonly Notice[] => {
    const outage = owed.get(key);
    owed.delete(key);
    return outage === undefined ? [] : [{ id: endId(outage, key), text }];
  };
  const forget = (key: string): void => {
    untoldEnds.delete(key);
    const notices = over(key, movingWords());
    if (notices.length > 0) void save(notices);
  };

  const lineOf = (key: string, settled: Promise<boolean>, refused: (line: Line) => void): Line => {
    const line: Line = { key, settled };
    void settled.then((isShown) => {
      line.isShown = isShown;
      if (isShown) return;
      if (opening === line) {
        opening = undefined;
        told.clear();
        refusals.clear();
        awaitRoles();
      }
      refused(line);
    });
    return line;
  };
  const open = (key: string, text: string, refused: (line: Line) => void, words?: string): Line => {
    const tellIt = (): Promise<boolean> => tellFirst(key, text, words);
    return lineOf(key, waitingEnds === undefined ? tellIt() : waitingEnds.then(tellIt), refused);
  };
  const tellEnd = async (key: string, text: string): Promise<void> => {
    untoldEnds.delete(key);
    const outage = owed.get(key);
    const notices = over(key, text);
    if (await note(text, { id: notices[0]?.id })) {
      if (notices.length > 0) await save(notices);
      return;
    }
    untoldEnds.set(key, text);
    if (outage !== undefined && !owed.has(key)) owed.set(key, outage);
  };
  const tellUntoldEnds = (): void => {
    for (const [key, text] of [...untoldEnds]) {
      const isSilentAgain = key === SESSION ? told.size > 0 : silentRoles.has(key);
      if (!isSilentAgain) void tellEnd(key, text);
    }
  };
  const end = (key: string, line: Line | undefined, text: string): void => {
    if (line === undefined || line.isShown === true) {
      void tellEnd(key, text);
      return;
    }
    const ended: Promise<void> = Promise.all([line.settled, waitingEnds]).then(([isShown]) => {
      if (isShown) void tellEnd(key, text);
      if (waitingEnds === ended) waitingEnds = undefined;
    });
    waitingEnds = ended;
  };

  const awaitRole = (key: string, waiting: RoleSilence): void => {
    if (waiting.line !== undefined || told.size > 0) return;
    waiting.cancel = clock.setTimer(ROLE_SILENCE_WAIT_MS, () => {
      waiting.line = open(key, silentWords(waiting.since, waiting.role), (line) => {
        if (waiting.line !== line) return;
        waiting.line = undefined;
        if (silentRoles.get(key) === waiting) awaitRole(key, waiting);
      });
    });
  };
  const awaitRoles = (): void => {
    for (const [key, waiting] of silentRoles) awaitRole(key, waiting);
  };
  const cancelRoleWaits = (): void => {
    for (const { cancel } of silentRoles.values()) cancel?.();
  };
  const endRoleSilence = (key: string): Line | undefined => {
    const ended = silentRoles.get(key);
    ended?.cancel?.();
    silentRoles.delete(key);
    return ended?.line;
  };
  const dropRoleSilence = (key: string): void => {
    endRoleSilence(key);
    forget(key);
  };
  const endClaim = (key: string): Line | undefined => {
    const claim = givenUpRoles.get(key);
    if (claim !== "released") givenUpRoles.delete(key);
    return typeof claim === "object" ? claim : undefined;
  };
  const endRole = (key: string): void => {
    endClaim(key);
    dropRoleSilence(key);
  };
  const silence = (
    side: "path" | "presence" | "mail" | "refusal",
    text: string,
    words?: string
  ): void => {
    if (told.size === 0) {
      opening = open(SESSION, text, () => undefined, words);
      cancelRoleWaits();
    }
    told.add(side);
  };
  const refuseFurther = (text: string, words: string): Line => {
    const before = opening?.settled ?? Promise.resolve(true);
    const settled = before.then(async (isShown) => {
      const isTold = await (isShown ? tellFurther(text, words) : tellFirst(SESSION, text, words));
      if (!isTold) refusals.delete(words);
      return isShown || isTold;
    });
    return lineOf(SESSION, settled, () => undefined);
  };
  const refuse = (side: "path" | "refusal", text: string): void => {
    const words = digestOfWords(text);
    if (told.size > 0 && !refusals.has(words)) opening = refuseFurther(text, words);
    refusals.add(words);
    silence(side, text, words);
  };
  const move = (side: "path" | "presence" | "mail" | "refusal"): void => {
    if (!told.delete(side) || told.size > 0) return;
    refusals.clear();
    end(SESSION, opening, movingWords());
    opening = undefined;
    awaitRoles();
  };
  const foldRoles = (): void => {
    const lines = [...[...silentRoles.values()].map(({ line }) => line), ...givenUpRoles.values()];
    const shown = lines.filter(
      (line): line is Line => typeof line === "object" && line.isShown !== false
    );
    silentRoles.clear();
    givenUpRoles.clear();
    const [first] = shown;
    if (first === undefined) return;
    const ends = shown.flatMap(({ key }) => over(key, movingWords()));
    if (told.size === 0) {
      opening = first;
      void save([begun(SESSION, movingWords()), ...ends]);
    } else void save(ends);
    told.add("path");
  };
  const stopWaiting = (): void => {
    cancelMoving?.();
    cancelMoving = undefined;
  };
  const takeOverMail = (): void => {
    isMailLeftBehind = false;
    stopWaiting();
  };
  const endMailLeftBehind = (): void => {
    takeOverMail();
    move("mail");
  };

  return {
    silent(side, since) {
      if (side === "mail") takeOverMail();
      silence(side, side === "mail" ? mailSilentWords(since) : silentWords(since));
    },
    answers: move,
    refused(side, text) {
      refuse(side, text);
      if (side === "path" || !isMailLeftBehind) return;
      takeOverMail();
      told.delete("mail");
    },
    mailFlows() {
      refusals.clear();
      move("refusal");
      tellUntoldEnds();
    },
    roleSilent(role, since) {
      const key = roleKey(role);
      const claim = givenUpRoles.get(key);
      if (claim === "released") return false;
      const line = typeof claim === "object" ? claim : undefined;
      if (line !== undefined) givenUpRoles.set(key, "claimed");
      const waiting: RoleSilence = { role: role.role, since, line };
      silentRoles.set(key, waiting);
      awaitRole(key, waiting);
      return true;
    },
    roleAnswers(role) {
      const key = roleKey(role);
      const line = endRoleSilence(key);
      if (line === undefined) return;
      if (givenUpRoles.has(key)) givenUpRoles.set(key, line);
      else end(key, line, movingWords(role.role));
    },
    roleHeld(role) {
      const key = roleKey(role);
      lostRoles.delete(key);
      const line = endClaim(key);
      if (line !== undefined) end(key, line, movingWords(role.role));
    },
    roleGone(role) {
      const key = roleKey(role);
      lostRoles.add(key);
      endRole(key);
    },
    roleRefused(role) {
      lostRoles.add(roleKey(role));
      endRole(roleKey(role));
    },
    releaseRole(role) {
      const key = roleKey(role);
      givenUpRoles.set(key, "released");
      dropRoleSilence(key);
    },
    claimRole(role) {
      const key = roleKey(role);
      if (lostRoles.delete(key)) dropRoleSilence(key);
      if (givenUpRoles.get(key) === "released") givenUpRoles.set(key, "claimed");
    },
    tellPath({ kind, text }) {
      if (kind === "silent") {
        refusals.clear();
        silence("path", text);
      } else if (kind === "recovered") move("path");
      else refuse("path", text);
    },
    connectionOf(path) {
      let isStanding = false;
      return (isUp) => {
        if (isUp && isStanding) move("path");
        if (isUp === isStanding) return;
        isStanding = isUp;
        stopWaiting();
        if (!isUp) return;
        if (path === "relay") foldRoles();
        move("path");
        tellUntoldEnds();
        if (!isMailLeftBehind) return;
        if (path === "relay") endMailLeftBehind();
        else cancelMoving = clock.setTimer(MAIL_MOVES_AFTER_MS, endMailLeftBehind);
      };
    },
    libraryStopped() {
      stopWaiting();
      cancelRoleWaits();
      foldRoles();
      if (told.delete("presence")) told.add("path");
      if (told.delete("refusal")) told.add("mail");
      isMailLeftBehind = told.has("mail");
    },
    resume(noticeIds) {
      for (const words of openRefusals(noticeIds).values()) refusals.add(words);
      for (const [key, outage] of owedEnds(noticeIds)) {
        owed.set(key, outage);
        const line: Line = { key, settled: Promise.resolve(true), isShown: true };
        if (key !== SESSION) {
          givenUpRoles.set(key, line);
        } else if (told.size === 0) {
          told.add("mail");
          isMailLeftBehind = true;
          opening = line;
        }
      }
    },
  };
}
