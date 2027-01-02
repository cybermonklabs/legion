import type { RoleName, RoleNotice } from "../native/host";
import { claimedAgainWords, roleWords } from "./session-mail-words";
import { roleKey, type SessionOutage } from "./session-outage";

const CLAIM_AGAIN_MS = 60_000;

export interface SessionRoles {
  tell(role: RoleName, notice: RoleNotice): void;
  release(role: RoleName): void;
  tellGrant(role: RoleName, text?: string): void;
  claimUnderWay(role: RoleName): string | undefined;
}

export interface SessionRolesOptions {
  readonly outage: SessionOutage;
  readonly now: () => number;
  readonly newId: () => string;
  readonly earlierHere: readonly string[];
  readonly claimRole: (role: RoleName, previous?: string) => void;
  readonly roleAnswered: (role: RoleName, isHeld: boolean, isRegained?: boolean) => void;
  readonly awaitsRole?: ((role: RoleName) => boolean) | undefined;
  readonly takeBack: (role: RoleName) => void;
  readonly note: (text: string) => Promise<boolean>;
  readonly owe: (id: string, text: string) => Promise<void>;
}

export function createSessionRoles(options: SessionRolesOptions): SessionRoles {
  const { outage, now, newId, earlierHere, owe } = options;
  const openClaims = new Map<string, "unanswered" | "pending">();
  const losses = new Map<string, Promise<void>>();
  const held = new Map<string, "told" | "not told">();
  const reclaimed = new Set<string>();
  const claimedAgainAt = new Map<string, number>();
  const claimedFrom = new Set<string>();
  const barred = new Set<string>();

  const oweLoss = (key: string, text: string): void => {
    const shown = owe(newId(), text);
    losses.set(key, shown);
    void shown.then(() => {
      if (losses.get(key) === shown) losses.delete(key);
    });
  };
  const note = (key: string, text: string): void => {
    const loss = losses.get(key);
    if (loss === undefined) void options.note(text);
    else void loss.then(() => options.note(text));
  };
  const isAwaited = (role: RoleName): boolean =>
    !openClaims.has(roleKey(role)) && options.awaitsRole?.(role) === true;
  const claimsAgain = (role: RoleName, holder: string | undefined, wasHeld: boolean): boolean => {
    const key = roleKey(role);
    if (holder === undefined) {
      const claimedAt = claimedAgainAt.get(key);
      const isTooSoon = claimedAt !== undefined && now() - claimedAt < CLAIM_AGAIN_MS;
      if (!wasHeld || isTooSoon) return false;
      claimedAgainAt.set(key, now());
    } else {
      const claim = JSON.stringify([holder, key]);
      if (!earlierHere.includes(holder) || claimedFrom.has(claim)) return false;
      claimedFrom.add(claim);
    }
    return true;
  };

  return {
    tell(role, notice) {
      const key = roleKey(role);
      switch (notice.kind) {
        case "silent": {
          const counts = outage.roleSilent(role, notice.since);
          if (!counts || held.has(key) || openClaims.has(key) || isAwaited(role)) return;
          openClaims.set(key, "unanswered");
          return;
        }
        case "answers":
          return outage.roleAnswers(role);
        case "held": {
          const isAsked = openClaims.delete(key);
          held.set(key, isAsked ? "told" : (held.get(key) ?? "not told"));
          const isRegained = reclaimed.delete(key);
          barred.delete(key);
          if (isAsked) note(key, roleWords(role, notice));
          outage.roleHeld(role);
          return options.roleAnswered(role, true, isRegained);
        }
        case "pending":
          if (openClaims.get(key) === "pending" || isAwaited(role)) return;
          openClaims.set(key, "pending");
          return note(key, roleWords(role, notice));
        case "newer":
          void owe(`newer:${notice.mail.copy}`, roleWords(role, notice));
          return;
        case "lost":
        case "not-allowed": {
          const wasHeld = held.delete(key);
          const isSilent = isAwaited(role) && (notice.kind === "lost" || barred.has(key));
          if (notice.kind === "not-allowed") barred.add(key);
          if (notice.kind === "lost") outage.roleGone(role);
          else outage.roleRefused(role);
          options.takeBack(role);
          const holder = notice.kind === "lost" ? notice.holder : undefined;
          const isToldAlready =
            reclaimed.has(key) && !wasHeld && notice.kind === "lost" && holder === undefined;
          if (notice.kind === "lost" && claimsAgain(role, holder, wasHeld)) {
            if (wasHeld) {
              openClaims.set(key, "unanswered");
              reclaimed.add(key);
              oweLoss(key, roleWords(role, notice));
            }
            return options.claimRole(role, holder);
          }
          reclaimed.delete(key);
          openClaims.delete(key);
          options.roleAnswered(role, false);
          if (!isToldAlready && !isSilent) oweLoss(key, roleWords(role, notice));
          return;
        }
        default:
          void owe(newId(), roleWords(role, notice));
      }
    },
    release(role) {
      const key = roleKey(role);
      held.delete(key);
      reclaimed.delete(key);
      openClaims.delete(key);
      outage.releaseRole(role);
    },
    tellGrant(role, text = roleWords(role, { kind: "held" })) {
      const key = roleKey(role);
      const told = held.get(key);
      if (told === "not told") {
        held.set(key, "told");
        note(key, text);
      } else if (told === undefined && !openClaims.has(key)) openClaims.set(key, "unanswered");
    },
    claimUnderWay: (role) => (reclaimed.has(roleKey(role)) ? claimedAgainWords(role) : undefined),
  };
}
