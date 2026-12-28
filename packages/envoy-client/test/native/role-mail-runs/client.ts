import {
  encodeRoleCatchupRequest,
  encodeRoleClaimRequest,
  encodeRoleLeaseReadRequest,
  encodeRoleReceiptRequest,
  encodeRoleRefuseRequest,
  encodeRoleReleaseRequest,
} from "@legion/contracts/envoy-native";
import type { RoleHost, RoleName, RoleNotice, RoleWord } from "../../../src/native/host";
import type { RoleRequest } from "../../../src/native/role";
import { type RoleHolder, RoleMail, type RoleWire } from "../../../src/native/role-mail";
import { decodeAnswer } from "./calls";
import type { Letter, Rights } from "./data";
import type { Answer, Client, Env, Outside, Told } from "./world";

export function startRoleMail(outside: Outside, env: Env): Client {
  const words: Record<Answer, RoleWord> = {
    handled: "handled",
    "handled before": "handled-before",
    "not now": "not-now",
    never: { never: { kind: env.refusal } },
  };
  const { names } = outside;
  const letterOf = ({ project }: RoleName): Letter => (names.a.project === project ? "a" : "b");
  let rights: Rights = env.rights;
  const putOffs: Record<Letter, number> = { a: 0, b: 0 };
  let isOver = false;
  const wire: RoleWire = {
    send: (request, answer) => {
      let waits = true;
      outside.call(request.verb, rights, bodyOf(request), (raw) => {
        const read = decodeAnswer(request.verb, raw);
        if (waits && read !== undefined) answer(read);
      });
      return () => {
        waits = false;
      };
    },
    close: () => {},
    beat: (end, answer) => {
      let waits = true;
      outside.heartbeat(end, (read) => {
        if (waits && read !== undefined) answer(read);
      });
      return () => {
        waits = false;
      };
    },
  };
  const host: RoleHost = {
    give: (item) => {
      const l = letterOf(item.role);
      const answer = item.answer as (word: RoleWord) => void;
      const say = (word: Answer) => {
        if (word === "not now") putOffs[l] += 1;
        answer(words[word]);
        return putOffs[l];
      };
      const given =
        item.kind === "gap"
          ? outside.gap(l, item.at, putOffs[l], say)
          : outside.handle(l, item.mail, item.envelope, putOffs[l], say);
      if (given) return;
      putOffs[l] += 1;
      throw new Error("the host has nothing");
    },
    tell: (role, notice) => {
      const told = toldOf(notice);
      if (told !== undefined) outside.tell(letterOf(role), told);
    },
    tellSession: () => {},
  };
  const mail = new RoleMail({
    session: env.session,
    process: env.process,
    wire,
    host,
    log: () => {},
    clock: outside.clock,
    random: () => 0.5,
  });
  const asks: Record<Letter, number> = { a: 0, b: 0 };
  for (const l of env.roles) mail.want(names[l], env.previous);
  mail.up();
  return {
    claim: (l, byForce) => {
      const name = names[l];
      asks[l] += 1;
      const ask = asks[l];
      if (!byForce) {
        mail.want(name);
        return;
      }
      const claimByForce = (holder: RoleHolder): void => {
        if (isOver || ask !== asks[l]) return;
        if (holder === "not-known") void mail.holder(name).then(claimByForce);
        else if (holder.result === "not_allowed") mail.take(name);
        else if (holder.result === "lease" && holder.holder !== null) {
          mail.take(name, holder.holder_epoch);
        } else mail.want(name);
      };
      void mail.holder(name).then(claimByForce);
    },
    release: (l) => {
      asks[l] += 1;
      void mail.release(names[l], "release");
    },
    handBack: (l) => {
      asks[l] += 1;
      void mail.release(names[l], "hand_back");
    },
    rights: (next) => {
      rights = next;
      mail.rights();
    },
    down: () => mail.down(),
    up: () => mail.up(),
    push: (role, epoch) => mail.push(role, epoch),
    stop: (withinMs) => void mail.close(withinMs),
    crash: () => {
      isOver = true;
      mail.crash();
    },
  };
}

function toldOf(notice: RoleNotice): Told | undefined {
  switch (notice.kind) {
    case "not-allowed":
      return "not allowed";
    case "silent":
      return "no answer";
    case "answers":
      return undefined;
    default:
      return notice.kind;
  }
}

function bodyOf({ verb, request }: RoleRequest): string {
  switch (verb) {
    case "claim":
      return encodeRoleClaimRequest(request);
    case "read":
      return encodeRoleLeaseReadRequest(request);
    case "catchup":
      return encodeRoleCatchupRequest(request);
    case "receipt":
      return encodeRoleReceiptRequest(request);
    case "refuse":
      return encodeRoleRefuseRequest(request);
    case "release":
      return encodeRoleReleaseRequest(request);
  }
}
