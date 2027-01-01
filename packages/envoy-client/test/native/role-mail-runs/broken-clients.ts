import { encodeRoleLeaseReadRequest } from "@legion/contracts/envoy-native";
import { decodeAnswer } from "./calls";
import { startRoleMail } from "./client";
import type { Letter } from "./data";
import type { Client, Env, Outside, StartClient, Told } from "./world";

const SOON_MS = 1_000;

type Change = Partial<Omit<Outside, "clock" | "names">>;
type Breaks = (outside: Outside, env: Env) => Change;

const changed = (body: string, change: Record<string, unknown>): string =>
  JSON.stringify({ ...JSON.parse(body), ...change });

const without = (body: string, name: string): string => {
  const { [name]: _, ...rest } = JSON.parse(body) as Record<string, unknown>;
  return JSON.stringify(rest);
};

export const BROKEN_CLIENTS: Record<string, Breaks> = {
  "claims by force from the start": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, verb === "claim" ? changed(body, { mode: "hard" }) : body, answer),
  }),
  "leaves the epoch out of a claim by force": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, verb === "claim" ? without(body, "if_epoch") : body, answer),
  }),
  "claims softly instead of by force without an epoch": (out) => ({
    call: (verb, rights, body, answer) => {
      const isBlind = verb === "claim" && JSON.parse(body).if_epoch === undefined;
      out.call(verb, rights, isBlind ? changed(body, { mode: "soft" }) : body, answer);
    },
  }),
  "names another epoch at the next try of a claim by force": (out) => {
    let tries = 0;
    return {
      call: (verb, rights, body, answer) => {
        const { mode, if_epoch: named } = JSON.parse(body);
        const isByForce = verb === "claim" && mode === "hard" && named !== undefined;
        if (isByForce) tries += 1;
        const isAgain = isByForce && tries > 1;
        out.call(verb, rights, isAgain ? changed(body, { if_epoch: named + 1 }) : body, answer);
      },
    };
  },
  "claims under the name of another process": (out) => ({
    call: (verb, rights, body, answer) => {
      const other = { client_instance_id: "another" };
      out.call(verb, rights, verb === "claim" ? changed(body, other) : body, answer);
    },
  }),
  "states the rights that it started with": (out, env) => ({
    call: (verb, _rights, body, answer) => out.call(verb, env.rights, body, answer),
  }),
  "names another seq in a receipt": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, verb === "receipt" ? changed(body, { seq: 99 }) : body, answer),
  }),
  "refuses a message for another reason than the host": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(
        verb,
        rights,
        verb === "refuse" ? changed(body, { reason: { kind: "malformed" } }) : body,
        answer
      ),
  }),
  "sends a receipt for a message that the host refuses": (out) => ({
    call: (verb, rights, body, answer) => {
      if (verb === "refuse") out.call("receipt", rights, without(body, "reason"), answer);
      else out.call(verb, rights, body, answer);
    },
  }),
  "sends receipts that cannot be read": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, verb === "receipt" ? "{}" : body, answer),
  }),
  "sends no receipt": (out) => ({
    call: (verb, rights, body, answer) => {
      if (verb !== "receipt") out.call(verb, rights, body, answer);
    },
  }),
  "sends no release": (out) => ({
    call: (verb, rights, body, answer) => {
      if (verb !== "release") out.call(verb, rights, body, answer);
    },
  }),
  "never asks who holds a role": (out) => ({
    call: (verb, rights, body, answer) => {
      if (verb !== "read") out.call(verb, rights, body, answer);
    },
  }),
  "does not read the mail on a new connection": (out) => {
    let reads = 0;
    return {
      call: (verb, rights, body, answer) => {
        if (verb === "catchup") reads += 1;
        if (verb !== "catchup" || reads < 4) out.call(verb, rights, body, answer);
      },
    };
  },
  "sends each receipt twice in one moment": (out) => ({
    call: (verb, rights, body, answer) => {
      out.call(verb, rights, body, answer);
      if (verb === "receipt") out.call(verb, rights, body, () => {});
      if (verb === "receipt") out.call(verb, rights, body, () => {});
    },
  }),
  "asks who holds a role beside each claim": (out) => ({
    call: (verb, rights, body, answer) => {
      out.call(verb, rights, body, answer);
      const name = JSON.parse(body) as { readonly role: string; readonly project: string };
      if (verb === "claim") out.call("read", rights, encodeRoleLeaseReadRequest(name), () => {});
    },
  }),
  "repeats a call before the wait that the service named": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, body, (raw) => {
        answer(raw);
        const { result } = JSON.parse(raw === "" ? "{}" : raw) as { result?: string };
        if (result === "unavailable") out.call(verb, rights, body, () => {});
      }),
  }),
  "releases where the host hands back": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(
        verb,
        rights,
        verb === "release" ? changed(body, { mode: "release" }) : body,
        answer
      ),
  }),
  "hands back where the host releases": (out) => ({
    call: (verb, rights, body, answer) =>
      out.call(
        verb,
        rights,
        verb === "release" ? changed(body, { mode: "hand_back" }) : body,
        answer
      ),
  }),
  "claims before its first heartbeat": (out) => ({
    heartbeat: (end, answer) => void out.clock.setTimer(100, () => out.heartbeat(end, answer)),
  }),
  "sends one heartbeat alone": (out) => {
    let beats = 0;
    return {
      heartbeat: (end, answer) => {
        beats += 1;
        if (end || beats === 1) out.heartbeat(end, answer);
      },
    };
  },
  "sends each heartbeat three times": (out) => ({
    heartbeat: (end, answer) => {
      for (const heard of [answer, () => {}, () => {}]) out.heartbeat(end, heard);
    },
  }),
  "does not say that it ends": (out) => ({
    heartbeat: (end, answer) => {
      if (!end) out.heartbeat(end, answer);
    },
  }),
  "gives a message twice beside its open call": (out) => ({
    handle: (l, copy, envelope, count, answer) => {
      const isTaken = out.handle(l, copy, envelope, count, answer);
      out.handle(l, copy, envelope, count, () => count);
      return isTaken;
    },
  }),
  "gives a message with another text": (out) => ({
    handle: (l, copy, envelope, count, answer) =>
      out.handle(l, { ...copy, first_at: copy.first_at + 1 }, envelope, count, answer),
  }),
  "counts no not now": (out) => ({
    handle: (l, copy, envelope, _count, answer) => out.handle(l, copy, envelope, 0, answer),
  }),
  "keeps a gap to itself": () => ({ gap: () => true }),
  "gives the mail of one role to the other": (out) => ({
    handle: (l, copy, envelope, count, answer) =>
      out.handle(l === "a" ? "b" : "a", copy, envelope, count, answer),
  }),
  "says nothing of a loss": (out) => ({
    tell: (l, told) => {
      if (told !== "lost") out.tell(l, told);
    },
  }),
  "says nothing of a role that stands still": (out) => ({
    tell: (l, told) => {
      if (told !== "no answer") out.tell(l, told);
    },
  }),
  "says nothing of a pending role": (out) => ({
    tell: (l, told) => {
      if (told !== "pending") out.tell(l, told);
    },
  }),
  "takes each other holder for one that keeps the role": (out, env) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, body, (raw) => {
        const read = decodeAnswer(verb, raw);
        const holder = read !== undefined && "holder" in read ? read.holder : undefined;
        const l = out.letterOf(JSON.parse(body));
        if (l !== undefined && holder && holder.session !== env.session) out.tell(l, "lost");
        answer(raw);
      }),
  }),
  "claims a role that it has called lost": (out, env) => {
    const last: Partial<Record<Letter, string>> = {};
    return {
      call: (verb, rights, body, answer) => {
        const l = out.letterOf(JSON.parse(body));
        if (verb === "claim" && l !== undefined) last[l] = body;
        out.call(verb, rights, body, answer);
      },
      tell: (l, told) => {
        out.tell(l, told);
        const body = last[l];
        if (told !== "lost" || body === undefined) return;
        out.clock.setTimer(SOON_MS, () => out.call("claim", env.rights, body, () => {}));
      },
    };
  },
  "claims again at each refusal in its own name": (out, env) => ({
    call: (verb, rights, body, answer) =>
      out.call(verb, rights, body, (raw) => {
        answer(raw);
        const read = decodeAnswer(verb, raw);
        const holder = read?.result === "refused" && "holder" in read ? read.holder : undefined;
        if (holder?.session === env.session) out.call(verb, rights, body, answer);
      }),
  }),
  "says nothing of a refusal": (out) => ({
    tell: (l, told) => {
      if (told !== "not allowed") out.tell(l, told);
    },
  }),
  "says each word twice": (out) => ({
    tell: (l, told) => {
      out.tell(l, told);
      out.tell(l, told);
    },
  }),
  "says lost of a role that it holds": (out) => ({
    tell: (l, told) => {
      out.tell(l, told);
      if (told === "held") out.tell(l, "lost");
    },
  }),
  "says held once more after the host has let the role go": (out) => {
    const last: Partial<Record<Letter, Told>> = {};
    return {
      tell: (l, told) => {
        last[l] = told;
        out.tell(l, told);
      },
      call: (verb, rights, body, answer) => {
        out.call(verb, rights, body, answer);
        const l = out.letterOf(JSON.parse(body));
        if (verb === "release" && l !== undefined && last[l] === "held") out.tell(l, "held");
      },
    };
  },
};

export function startBroken(breaks: Breaks): StartClient {
  return (outside, env): Client => startRoleMail({ ...outside, ...breaks(outside, env) }, env);
}
