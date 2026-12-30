import type { RoleLeaseHolder } from "@legion/contracts/envoy-native";
import type { RoleNotice } from "../../../src/native/host";
import type { RoleAnswer, RoleRequest } from "../../../src/native/role";
import type { RoleActorOptions } from "../../../src/native/role-actor";
import type { Order } from "./search";
import { ME } from "./service";
import type { OrderLibrary } from "./world";

type Change = (options: RoleActorOptions) => Partial<RoleActorOptions>;

interface BrokenClient {
  readonly breaks: Change;
  readonly order: Order;
  readonly fault: string;
}

const HELD: Order = ["want", "claim served"];
const PASSED_ON: Order = [...HELD, "other takes", "push", "read served"];

const hears =
  (change: (answer: RoleAnswer, request: RoleRequest) => RoleAnswer): Change =>
  ({ send }) => ({
    send: (request, answer) => send(request, (given) => answer(change(given, request))),
  });

const swallows =
  (isSwallowed: (request: RoleRequest, nth: number) => boolean): Change =>
  ({ send }) => {
    const sent = new Map<string, number>();
    return {
      send: (request, answer) => {
        const nth = (sent.get(request.verb) ?? 0) + 1;
        sent.set(request.verb, nth);
        return isSwallowed(request, nth) ? () => {} : send(request, answer);
      },
    };
  };

const tells =
  (change: RoleNotice, when: RoleNotice["kind"]): Change =>
  ({ host }) => ({
    host: {
      give: (item) => host.give(item),
      tell: (role, notice) => host.tell(role, notice.kind === when ? change : notice),
      tellSession: (notice) => host.tellSession(notice),
    },
  });

const namesTheHolderBefore = (): Change => {
  let before: RoleLeaseHolder | undefined;
  return hears((answer) => {
    if (answer.result === "lease" && answer.holder !== null) before = answer.holder;
    const isRefusal = answer.result === "refused" && answer.reason === "held_by_other";
    return isRefusal && before !== undefined ? { ...answer, holder: before } : answer;
  });
};

export const BROKEN_CLIENTS: Readonly<Record<string, BrokenClient>> = {
  "takes a role by force that its look found with another session": {
    breaks: hears((answer) =>
      answer.result === "lease" && answer.holder?.session !== ME.session
        ? { ...answer, holder: null }
        : answer
    ),
    order: ["other takes", "take blind", "read served"],
    fault: "a claim by force without an epoch goes, and the last thing was no free role",
  },
  "sends a claim by force twice": {
    breaks: ({ send }) => ({
      send: (request, answer) => {
        if (request.verb === "claim") send(request, answer);
        return send(request, answer);
      },
    }),
    order: ["take blind", "read served"],
    fault: "a claim by force without an epoch goes twice, and the first has no answer",
  },
  "keeps a claim by force back after its look": {
    breaks: swallows(({ verb }) => verb === "claim"),
    order: ["take blind", "read served"],
    fault: "a look finds nobody, and the claim by force does not go at once",
  },
  "never looks before a claim by force": {
    breaks: swallows(({ verb }) => verb === "read"),
    order: ["take blind"],
    fault: "the host's wish waits, and no call goes for it",
  },
  "keeps a lease that a restore has brought back": {
    breaks: swallows(({ verb }) => verb === "release"),
    order: [...PASSED_ON, "an old lease comes back", "beat", "read served"],
    fault: "an epoch that is over is still this session's, and no release goes for it",
  },
  "releases such a lease once more after the answer": {
    breaks: ({ send }) => ({
      send: (request, answer) =>
        send(request, (given) => {
          if (request.verb === "release") send(request, () => {});
          answer(given);
        }),
    }),
    order: [...PASSED_ON, "an old lease comes back", "beat", "read served", "release served"],
    fault: "a call goes out under an epoch that is over",
  },
  "names the holder that its last look has named": {
    breaks: namesTheHolderBefore(),
    order: [...PASSED_ON, "want", "other takes", "claim served"],
    fault: "the host hears of another holder than the one that the library knows",
  },
  "takes another process of its session for another session": {
    breaks: tells({ kind: "lost", holder: ME.session }, "pending"),
    order: ["earlier process holds", "want", "claim served"],
    fault: "the host hears lost for a role that its own session is known to have",
  },
  "takes another session for a process of its own": {
    breaks: tells({ kind: "pending" }, "lost"),
    order: ["other takes", "want", "claim served"],
    fault: "the host hears pending, and no process of its session is known to have the role",
  },
  "takes a slow grant for a new hold": {
    breaks: hears((answer) =>
      answer.result === "held" ? { ...answer, holder_epoch: answer.holder_epoch + 9n } : answer
    ),
    order: ["want", "claim arrives", "other takes", "ask", "time", "read served", "claim served"],
    fault: "the host hears held for a role that the library does not know as its own",
  },
  "claims at once after a superseded": {
    breaks: hears((answer) =>
      answer.result === "superseded" ? { result: "claim_again" } : answer
    ),
    order: [
      ...HELD,
      "handled",
      "want",
      "claim arrives",
      "other takes",
      "receipt served",
      "claim served",
    ],
    fault: "a claim goes before the library has asked who took the role",
  },
  "gives a wish up whose slow grant is over, though nobody has the role": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 1),
    order: [
      "want",
      "claim arrives",
      "other takes",
      "other releases",
      "ask",
      "time",
      "read served",
      "claim served",
    ],
    fault: "the host's wish is still open, and nothing goes for it",
  },
};

export function broken(library: OrderLibrary, breaks: Change): OrderLibrary {
  const { RoleActor } = library;
  return {
    ...library,
    RoleActor: class extends RoleActor {
      constructor(options: RoleActorOptions) {
        super({ ...options, ...breaks(options) });
      }
    },
  };
}
