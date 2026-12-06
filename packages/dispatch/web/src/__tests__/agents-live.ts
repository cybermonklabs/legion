import type {
  Agent,
  AgentsLiveBody,
  AgentsLiveView,
  DeliveryLiveDelta,
  DeliveryLiveRevs,
  LiveClientFrame,
  LiveServerFrame,
  LiveSubscribe,
} from "@legion/contracts";
import { act } from "@testing-library/react";

/** State rows and seen maps for the listener answer and the requested scope. A view of every
 *  session holds at most its first `bound` rows, and its `total` counts them all. */
export function agentsLiveBody(
  listed: readonly Agent[],
  view: AgentsLiveView = { kind: "agents", all: true, seen: true },
  status: Pick<AgentsLiveBody, "complete" | "listener"> = { complete: true, listener: "answered" },
  bound = Number.POSITIVE_INFINITY
): AgentsLiveBody {
  const query = "query" in view ? new URLSearchParams(view.query) : undefined;
  const ids = new Set(query?.getAll("id"));
  const roles = new Set(query?.getAll("role"));
  const scope = listed.filter(
    (agent) =>
      query === undefined ||
      ids.has(agent.session_id) ||
      agent.roles?.some((role) => roles.has(role))
  );
  scope.sort((a, b) => (a.session_id < b.session_id ? -1 : a.session_id > b.session_id ? 1 : 0));
  const selected = query === undefined ? scope.slice(0, bound) : scope;
  return {
    ...status,
    agents: selected.map((agent) => ({
      capabilities: agent.capabilities,
      dir: agent.dir,
      host: agent.host,
      last_seen: agent.state === "unresponsive" ? agent.last_seen : null,
      machine_id: agent.machine_id,
      roles: agent.roles,
      session_id: agent.session_id,
      state: agent.state === "unresponsive" ? "unresponsive" : "live",
      title: agent.title,
    })),
    total: scope.length,
    last_seen: view.seen
      ? Object.fromEntries(selected.map((row) => [row.session_id, row.last_seen]))
      : {},
    last_activity: view.seen
      ? Object.fromEntries(
          selected.flatMap((row) =>
            row.last_activity === null ? [] : [[row.session_id, row.last_activity]]
          )
        )
      : {},
    open_asks: view.seen
      ? Object.fromEntries(selected.map((row) => [row.session_id, row.open_asks]))
      : {},
    tmux_place: view.seen
      ? Object.fromEntries(
          selected.flatMap((row) =>
            row.tmux_place === undefined ? [] : [[row.session_id, row.tmux_place]]
          )
        )
      : {},
  };
}

interface Socket {
  readonly readyState: number;
  receive(frame: LiveServerFrame): void;
}

export interface ServedAgents {
  serve(held: readonly Agent[] | (() => readonly Agent[])): void;
  served(): readonly Agent[];
  send(held?: readonly Agent[]): Promise<void>;
  hold(): void;
  release(): Promise<void>;
  complete(value: boolean): void;
  listener(value: AgentsLiveBody["listener"]): void;
  /** The most rows a view of every session holds, as Dispatch cuts it at 5,000. */
  bound(value: number): void;
  subscribes(): LiveSubscribe[];
  frames(): number;
  heard(socket: Socket, frame: LiveClientFrame): void;
}

const MAPS = ["last_seen", "last_activity", "open_asks", "tmux_place"] as const;
const FIELDS = ["complete", "listener", "total"] as const;

interface ServedAgentSubscription {
  readonly socket: Socket;
  readonly view: AgentsLiveView;
  readonly sub: string;
  seq: number;
  revs: DeliveryLiveRevs | undefined;
  due: boolean;
}

/** A separate answer per scope. Content revisions make a changed set resume with only the rows
 *  and map entries that differ; an unchanged resume still receives one delta. */
export function servedAgents(): ServedAgents {
  let source: () => readonly Agent[] = () => [];
  let complete = true;
  let listener: AgentsLiveBody["listener"] = "answered";
  let bound = Number.POSITIVE_INFINITY;
  let holding = false;
  let frames = 0;
  const subscribes: LiveSubscribe[] = [];
  const subscriptions: ServedAgentSubscription[] = [];
  const revision = (value: unknown) =>
    Bun.hash(JSON.stringify(value)).toString(16).padStart(16, "0");
  const sendFrames = (only?: ServedAgentSubscription) => {
    if (holding) return;
    for (const subscription of subscriptions) {
      if ((only !== undefined && only !== subscription) || subscription.socket.readyState !== 1)
        continue;
      const body = agentsLiveBody(source(), subscription.view, { complete, listener }, bound);
      const next: DeliveryLiveRevs = {
        items: {
          agents: Object.fromEntries(body.agents.map((row) => [row.session_id, revision(row)])),
        },
        maps: Object.fromEntries(
          MAPS.map((name) => [
            name,
            Object.fromEntries(
              Object.entries(body[name]).map(([id, value]) => [id, revision(value)])
            ),
          ])
        ),
        counts: {},
        fields: Object.fromEntries(FIELDS.map((name) => [name, revision(body[name])])),
      };
      const previous = subscription.revs;
      if (!subscription.due && JSON.stringify(previous) === JSON.stringify(next)) continue;
      subscription.seq += 1;
      if (previous === undefined) {
        subscription.socket.receive({
          type: "snapshot",
          sub: subscription.sub,
          seq: String(subscription.seq),
          changed_at: null,
          body,
          revs: next,
        });
      } else {
        const rows = previous.items.agents ?? {};
        const upsert = body.agents.filter(
          (row) => rows[row.session_id] !== next.items.agents?.[row.session_id]
        );
        const remove = Object.keys(rows).filter((id) => next.items.agents?.[id] === undefined);
        const maps = Object.fromEntries(
          MAPS.flatMap((name) => {
            const before = previous.maps[name] ?? {};
            const after = next.maps[name] ?? {};
            const changed = [...new Set([...Object.keys(before), ...Object.keys(after)])].filter(
              (id) => before[id] !== after[id]
            );
            return changed.length === 0
              ? []
              : [[name, Object.fromEntries(changed.map((id) => [id, body[name][id] ?? null]))]];
          })
        ) as DeliveryLiveDelta["maps"];
        subscription.socket.receive({
          type: "delta",
          sub: subscription.sub,
          seq: String(subscription.seq),
          changed_at: null,
          items: { agents: { upsert, remove } },
          maps,
          counts: {},
          set: Object.fromEntries(
            FIELDS.filter((name) => previous.fields[name] !== next.fields[name]).map((name) => [
              name,
              body[name],
            ])
          ),
          revs: {
            items: {
              agents: Object.fromEntries([
                ...upsert.map((row) => [row.session_id, next.items.agents?.[row.session_id]]),
                ...remove.map((id) => [id, null]),
              ]),
            },
            maps: Object.fromEntries(
              MAPS.map((name) => [
                name,
                Object.fromEntries(
                  Object.keys(maps[name] ?? {}).map((id) => [id, next.maps[name]?.[id] ?? null])
                ),
              ])
            ),
            fields: next.fields,
          },
        });
      }
      subscription.revs = next;
      subscription.due = false;
      frames += 1;
    }
  };
  const serve = (held: readonly Agent[] | (() => readonly Agent[])) => {
    source = typeof held === "function" ? held : () => held;
  };
  return {
    serve,
    served: () => source(),
    complete: (value) => {
      complete = value;
    },
    listener: (value) => {
      listener = value;
    },
    bound: (value) => {
      bound = value;
    },
    hold: () => {
      holding = true;
    },
    async send(held) {
      if (held !== undefined) serve(held);
      await act(async () => sendFrames());
    },
    async release() {
      holding = false;
      await act(async () => sendFrames());
    },
    subscribes: () => [...subscribes],
    frames: () => frames,
    heard(socket, frame) {
      if (frame.type === "unsubscribe") {
        const at = subscriptions.findIndex(
          (held) => held.socket === socket && held.sub === frame.sub
        );
        if (at !== -1) subscriptions.splice(at, 1);
      } else if (frame.view.kind === "agents") {
        const resume =
          frame.resume !== undefined && "revs" in frame.resume ? frame.resume : undefined;
        subscribes.push(frame);
        const subscription: ServedAgentSubscription = {
          socket,
          view: frame.view,
          sub: frame.sub,
          seq: Number(resume?.seq ?? "0"),
          revs: resume?.revs,
          due: true,
        };
        subscriptions.push(subscription);
        sendFrames(subscription);
      }
    },
  };
}
