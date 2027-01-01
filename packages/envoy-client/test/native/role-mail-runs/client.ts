import {
  encodeRoleCatchupRequest,
  encodeRoleClaimRequest,
  encodeRoleLeaseReadRequest,
  encodeRoleReceiptRequest,
  encodeRoleRefuseRequest,
  encodeRoleReleaseRequest,
  type RoleLeaseHolder,
} from "@legion/contracts/envoy-native";
import type { HostWord, MailHost, RoleNotice } from "../../../src/native/host";
import { type MailWire, NativeMail, type RoleHolder } from "../../../src/native/native-mail";
import type { RoleRequest } from "../../../src/native/role";
import { decodeAnswer } from "./calls";
import type { Letter, Rights } from "./data";
import type { Answer, Client, Env, Outside, Told } from "./world";

export function startRoleMail(outside: Outside, env: Env): Client {
  const words: Record<Answer, HostWord> = {
    handled: "handled",
    "handled before": "handled-before",
    "not now": "not-now",
    never: "never",
  };
  const { names, letterOf } = outside;
  let rights: Rights = env.rights;
  const putOffs: Record<Letter, number> = { a: 0, b: 0 };
  const asks: Record<Letter, number> = { a: 0, b: 0 };
  const holds: Record<Letter, boolean> = { a: false, b: false };
  const isUs = (holder: RoleLeaseHolder) =>
    holder.session === env.session && holder.client_instance_id === env.process;
  let isOver = false;
  const wire: MailWire = {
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
  const host: MailHost = {
    give: (item) => {
      const l = letterOf(item.role);
      if (l === undefined) return;
      if (item.kind === "unreadable") {
        item.answer(outside.unreadable(l, item.copy) ? "handled-before" : "handled");
        return;
      }
      const answer = item.answer as (word: HostWord) => void;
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
      const l = letterOf(role);
      if (told === undefined || l === undefined) return;
      if (told === "not allowed") asks[l] += 1;
      if (told !== "newer" && told !== "no answer") holds[l] = told === "held";
      outside.tell(l, told);
    },
    tellSession: () => {},
  };
  const mail = new NativeMail({
    session: env.session,
    process: env.process,
    wire,
    capabilities: () => [],
    host,
    log: () => {},
    clock: outside.clock,
    random: () => 0.5,
  });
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
        if (holder === "not-known") {
          outside.asksWho(l);
          void mail.holder(name).then(claimByForce);
        } else if (holder.result !== "lease" || holder.holder === null) {
          outside.asksWho(l);
          mail.take(name);
        }
        else if (!isUs(holder.holder)) mail.take(name, holder.holder_epoch);
        else if (!holds[l]) mail.want(name);
      };
      void mail.holder(name).then(claimByForce);
    },
    release: (l) => {
      asks[l] += 1;
      holds[l] = false;
      void mail.release(names[l], "release");
    },
    handBack: (l) => {
      asks[l] += 1;
      holds[l] = false;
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
