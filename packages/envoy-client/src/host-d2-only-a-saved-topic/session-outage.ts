import type { NativeClock } from "../native/clock";
import type { RoleName } from "../native/host";
import { movingWords, silentWords } from "./session-mail-words";
import type { PathNotice, TransportPath } from "./transport-path";

const ROLE_SILENCE_WAIT_MS = 90_000;
const MAIL_MOVES_AFTER_MS = 150_000;

export type ToldSilences = Set<"path" | "presence" | "mail">;

export interface SessionOutage {
  silent(side: "presence" | "mail", since: number): void;
  answers(side: "presence" | "mail"): void;
  roleSilent(role: RoleName, since: number): void;
  roleAnswers(role: RoleName): void;
  roleHeld(role: RoleName): void;
  roleGone(role: RoleName): void;
  releaseRole(role: RoleName): void;
  claimRole(role: RoleName): void;
  tellPath(notice: PathNotice): void;
  connectionOf(path: TransportPath): (isUp: boolean) => void;
  libraryStopped(): void;
}

interface RoleSilence {
  readonly role: string;
  readonly since: number;
  isTold: boolean;
  cancel?: () => void;
}

export const roleKey = ({ role, project }: RoleName): string => JSON.stringify([project, role]);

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
  told,
}: {
  readonly clock: NativeClock;
  readonly note: (text: string) => void;
  readonly told: ToldSilences;
}): SessionOutage {
  const silentRoles = new Map<string, RoleSilence>();
  const givenUpRoles = new Map<string, "released" | "claimed" | "answered">();
  let isMailLeftBehind = told.has("mail");
  let cancelMoving: (() => void) | undefined;

  const awaitRole = (key: string, waiting: RoleSilence): void => {
    if (waiting.isTold || told.size > 0 || givenUpRoles.get(key) === "released") return;
    waiting.cancel = clock.setTimer(ROLE_SILENCE_WAIT_MS, () => {
      waiting.isTold = true;
      note(silentWords(waiting.since, waiting.role));
    });
  };
  const cancelRoleWaits = (): void => {
    for (const { cancel } of silentRoles.values()) cancel?.();
  };
  const endRoleSilence = (key: string): boolean => {
    const ended = silentRoles.get(key);
    ended?.cancel?.();
    silentRoles.delete(key);
    return ended?.isTold === true;
  };
  const endClaim = (key: string): boolean => {
    const claim = givenUpRoles.get(key);
    if (claim !== "released") givenUpRoles.delete(key);
    return claim === "answered";
  };
  const silence = (side: "path" | "presence" | "mail", text: string): void => {
    if (told.size === 0) {
      note(text);
      cancelRoleWaits();
    }
    told.add(side);
  };
  const move = (side: "path" | "presence" | "mail"): void => {
    if (!told.delete(side) || told.size > 0) return;
    note(movingWords());
    for (const [key, waiting] of silentRoles) awaitRole(key, waiting);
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
      silence(side, silentWords(since));
    },
    answers: move,
    roleSilent(role, since) {
      const key = roleKey(role);
      const isTold = givenUpRoles.get(key) === "answered";
      if (isTold) givenUpRoles.set(key, "claimed");
      const waiting: RoleSilence = { role: role.role, since, isTold };
      silentRoles.set(key, waiting);
      awaitRole(key, waiting);
    },
    roleAnswers(role) {
      const key = roleKey(role);
      if (!endRoleSilence(key)) return;
      if (givenUpRoles.has(key)) givenUpRoles.set(key, "answered");
      else note(movingWords(role.role));
    },
    roleHeld(role) {
      if (endClaim(roleKey(role))) note(movingWords(role.role));
    },
    roleGone(role) {
      const key = roleKey(role);
      endClaim(key);
      endRoleSilence(key);
    },
    releaseRole(role) {
      const key = roleKey(role);
      givenUpRoles.set(key, "released");
      const ended = silentRoles.get(key);
      if (ended === undefined) return;
      ended.cancel?.();
      ended.isTold = false;
    },
    claimRole(role) {
      const key = roleKey(role);
      if (givenUpRoles.get(key) !== "released") return;
      givenUpRoles.set(key, "claimed");
      const waiting = silentRoles.get(key);
      if (waiting !== undefined) awaitRole(key, waiting);
    },
    tellPath({ kind, text }) {
      if (kind === "silent") silence("path", text);
      else if (kind === "recovered") move("path");
      else note(text);
    },
    connectionOf(path) {
      let isStanding = false;
      return (isUp) => {
        if (isUp === isStanding) return;
        isStanding = isUp;
        stopWaiting();
        if (!isUp) return;
        move("path");
        if (!isMailLeftBehind) return;
        if (path === "relay") endMailLeftBehind();
        else cancelMoving = clock.setTimer(MAIL_MOVES_AFTER_MS, endMailLeftBehind);
      };
    },
    libraryStopped() {
      stopWaiting();
      cancelRoleWaits();
      const wasRoleTold =
        [...silentRoles.values()].some(({ isTold }) => isTold) ||
        [...givenUpRoles.values()].includes("answered");
      silentRoles.clear();
      givenUpRoles.clear();
      if (told.delete("presence") || wasRoleTold) told.add("path");
      isMailLeftBehind = told.has("mail");
    },
  };
}
