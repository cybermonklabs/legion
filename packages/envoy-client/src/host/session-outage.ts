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

interface Line {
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
  readonly note: (text: string) => Promise<boolean>;
  readonly told: ToldSilences;
}): SessionOutage {
  const silentRoles = new Map<string, RoleSilence>();
  const givenUpRoles = new Map<string, "released" | "claimed" | Line>();
  let opening: Line | undefined;
  let waitingEnds: Promise<void> | undefined;
  let isMailLeftBehind = told.has("mail");
  let cancelMoving: (() => void) | undefined;

  const open = (text: string, refused: (line: Line) => void): Line => {
    const settled = waitingEnds === undefined ? note(text) : waitingEnds.then(() => note(text));
    const line: Line = { settled };
    void settled.then((isShown) => {
      line.isShown = isShown;
      if (isShown) return;
      if (opening === line) {
        opening = undefined;
        told.clear();
        awaitRoles();
      }
      refused(line);
    });
    return line;
  };
  const end = (line: Line | undefined, text: string): void => {
    if (line === undefined || line.isShown === true) {
      void note(text);
      return;
    }
    const ended: Promise<void> = Promise.all([line.settled, waitingEnds]).then(([isShown]) => {
      if (isShown) void note(text);
      if (waitingEnds === ended) waitingEnds = undefined;
    });
    waitingEnds = ended;
  };

  const awaitRole = (key: string, waiting: RoleSilence): void => {
    if (waiting.line !== undefined || told.size > 0 || givenUpRoles.get(key) === "released") return;
    waiting.cancel = clock.setTimer(ROLE_SILENCE_WAIT_MS, () => {
      waiting.line = open(silentWords(waiting.since, waiting.role), (line) => {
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
  const endClaim = (key: string): Line | undefined => {
    const claim = givenUpRoles.get(key);
    if (claim !== "released") givenUpRoles.delete(key);
    return typeof claim === "object" ? claim : undefined;
  };
  const silence = (side: "path" | "presence" | "mail", text: string): void => {
    if (told.size === 0) {
      opening = open(text, () => undefined);
      cancelRoleWaits();
    }
    told.add(side);
  };
  const move = (side: "path" | "presence" | "mail"): void => {
    if (!told.delete(side) || told.size > 0) return;
    end(opening, movingWords());
    opening = undefined;
    awaitRoles();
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
      const claim = givenUpRoles.get(key);
      const line = typeof claim === "object" ? claim : undefined;
      if (line !== undefined) givenUpRoles.set(key, "claimed");
      const waiting: RoleSilence = { role: role.role, since, line };
      silentRoles.set(key, waiting);
      awaitRole(key, waiting);
    },
    roleAnswers(role) {
      const key = roleKey(role);
      const line = endRoleSilence(key);
      if (line === undefined) return;
      if (givenUpRoles.has(key)) givenUpRoles.set(key, line);
      else end(line, movingWords(role.role));
    },
    roleHeld(role) {
      const line = endClaim(roleKey(role));
      if (line !== undefined) end(line, movingWords(role.role));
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
      ended.line = undefined;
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
      else void note(text);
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
      const lines = [...silentRoles.values()].map(({ line }) => line);
      const ofRole = [...lines, ...givenUpRoles.values()].find(
        (line): line is Line => typeof line === "object" && line.isShown !== false
      );
      silentRoles.clear();
      givenUpRoles.clear();
      if (told.size === 0) opening = ofRole;
      if (told.delete("presence") || ofRole !== undefined) told.add("path");
      isMailLeftBehind = told.has("mail");
    },
  };
}
