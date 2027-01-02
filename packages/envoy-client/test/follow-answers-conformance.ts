import { expect, test } from "bun:test";
import { legacyAgentSubject, ROLE_TOPIC_PREFIX, uncapturedTopicWarning } from "@legion/contracts";
import type { FollowTool, SubscribeAnswer, UnsubscribeAnswer } from "../src/host/follow-answers";
import { projectRefusal } from "./subscribe-answer";

const TOPIC = "notifications.team.deploys";
const WIDE = `${TOPIC}.>`;
const OTHER = "notifications.team.reviews";
const ROLE = "release-captain";
const ROLE_TOPIC = `${ROLE_TOPIC_PREFIX}${ROLE}`;
const REASON = "topic_not_in_project";
const DOWN = "the listener takes no registration";
const PULL_REQUEST = "notifications.github.acme.widgets.pr.7";
const CHECKS = `${PULL_REQUEST}.checks`;
const EVERY = `${PULL_REQUEST}.>`;

export const FOLLOWED_BEFORE_THE_STOP = TOPIC;
export const NO_NATS_SERVER = "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)";

interface Fault {
  readonly refuses?: string;
  readonly warnsOf?: string;
  readonly isDown?: true;
}

export class FollowListener {
  #fault: Fault = {};
  #requests = 0;
  readonly #leaving = Promise.withResolvers<void>();
  #released: Promise<void> | undefined;

  meet(fault: Fault): void {
    this.#fault = fault;
  }

  requests(): number {
    return this.#requests;
  }

  failure(subscribed: readonly string[] = []): Response | undefined {
    this.#requests += 1;
    const { isDown, refuses } = this.#fault;
    if (isDown) return Response.json({ error: DOWN }, { status: 400 });
    if (refuses === undefined || !subscribed.includes(refuses)) return undefined;
    return Response.json(projectRefusal([refuses], REASON), { status: 403 });
  }

  warnings(session: string): { readonly warnings?: readonly string[] } {
    const { warnsOf } = this.#fault;
    return warnsOf === undefined ? {} : { warnings: [uncapturedTopicWarning(warnsOf, session)] };
  }

  holdLeaving(): { readonly began: Promise<void>; readonly release: () => void } {
    const held = Promise.withResolvers<void>();
    this.#released = held.promise;
    return { began: this.#leaving.promise, release: held.resolve };
  }

  async leave(): Promise<void> {
    this.#leaving.resolve();
    await this.#released;
  }
}

type FollowToolEnd = { readonly answer: unknown } | { readonly refusal: string };

export interface FollowHost {
  readonly session: string;
  call(tool: string, args: Readonly<Record<string, unknown>>): Promise<FollowToolEnd>;
  listed(): readonly string[];
  close(): Promise<void>;
}

type FollowState = "messages on" | "messages off" | "stopping";

export type FollowHosts = Readonly<
  Record<FollowState, (listener: FollowListener) => Promise<FollowHost>>
>;

type StepEnd =
  | { readonly answer: SubscribeAnswer | UnsubscribeAnswer }
  | { readonly refusal: string };

interface Step {
  readonly tool: FollowTool;
  readonly topics?: readonly string[];
  readonly fault?: Fault;
  readonly end: StepEnd;
  readonly listed?: readonly string[];
}

interface FollowCase {
  readonly name: string;
  readonly state: FollowState;
  readonly role?: string;
  steps(names: { readonly inbox: string; readonly session: string }): readonly Step[];
}

const subscribed = (answer: Partial<SubscribeAnswer>): StepEnd => ({
  answer: { added: [], already: [], refused: [], warnings: [], ...answer },
});
const unsubscribed = (answer: Partial<UnsubscribeAnswer>): StepEnd => ({
  answer: { removed: [], kept: [], ...answer },
});

const CASES: readonly FollowCase[] = [
  {
    name: "what is new, what was followed before, what goes and what stays",
    state: "messages on",
    steps: ({ inbox }) => [
      { tool: "envoy_subscribe", topics: [WIDE], end: subscribed({ added: [TOPIC, WIDE] }) },
      {
        tool: "envoy_subscribe",
        topics: [OTHER, WIDE, inbox],
        end: subscribed({ added: [OTHER], already: [TOPIC, WIDE, inbox] }),
        listed: [inbox, TOPIC, WIDE, OTHER],
      },
      {
        tool: "envoy_unsubscribe",
        topics: [WIDE, inbox],
        end: unsubscribed({ removed: [TOPIC, WIDE], kept: [inbox] }),
        listed: [inbox, OTHER],
      },
      { tool: "envoy_unsubscribe", topics: [WIDE], end: unsubscribed({}) },
      {
        tool: "envoy_unsubscribe",
        end: unsubscribed({ removed: [OTHER], kept: [inbox] }),
        listed: [inbox],
      },
    ],
  },
  {
    name: "a pull request that a topic of it adds, which stays while another of its topics does",
    state: "messages on",
    steps: ({ inbox }) => [
      {
        tool: "envoy_subscribe",
        topics: ["github.acme.widgets.pr.7.checks"],
        end: subscribed({ added: [PULL_REQUEST, CHECKS] }),
      },
      {
        tool: "envoy_subscribe",
        topics: [EVERY],
        end: subscribed({ added: [EVERY], already: [PULL_REQUEST] }),
        listed: [inbox, PULL_REQUEST, CHECKS, EVERY],
      },
      {
        tool: "envoy_unsubscribe",
        topics: [CHECKS],
        end: unsubscribed({ removed: [CHECKS] }),
        listed: [inbox, PULL_REQUEST, EVERY],
      },
      {
        tool: "envoy_unsubscribe",
        topics: [EVERY],
        end: unsubscribed({ removed: [PULL_REQUEST, EVERY] }),
        listed: [inbox],
      },
    ],
  },
  {
    name: "each topic that the listener refuses, with its reason",
    state: "messages on",
    steps: () => {
      const refused = [{ topic: OTHER, reason: REASON }];
      return [
        {
          tool: "envoy_subscribe",
          topics: [OTHER, TOPIC],
          fault: { refuses: OTHER },
          end: subscribed({ added: [TOPIC], refused }),
        },
        { tool: "envoy_subscribe", topics: [OTHER], end: subscribed({ added: [OTHER] }) },
        {
          tool: "envoy_subscribe",
          topics: [OTHER, TOPIC],
          fault: { refuses: OTHER },
          end: subscribed({ already: [TOPIC], refused }),
        },
        { tool: "envoy_unsubscribe", topics: [OTHER], end: unsubscribed({}) },
      ];
    },
  },
  {
    name: "a warning, and a registration that fails and stays saved",
    state: "messages on",
    steps: ({ inbox, session }) => {
      const failed = { registration_error: expect.stringContaining(DOWN) as unknown as string };
      return [
        {
          tool: "envoy_subscribe",
          topics: [TOPIC],
          fault: { warnsOf: TOPIC },
          end: subscribed({ added: [TOPIC], warnings: [uncapturedTopicWarning(TOPIC, session)] }),
        },
        {
          tool: "envoy_subscribe",
          topics: [OTHER],
          fault: { isDown: true },
          end: subscribed({ added: [OTHER], ...failed }),
        },
        {
          tool: "envoy_subscribe",
          topics: [OTHER],
          end: subscribed({ already: [OTHER] }),
          listed: [inbox, TOPIC, OTHER],
        },
        {
          tool: "envoy_unsubscribe",
          topics: [OTHER],
          fault: { isDown: true },
          end: unsubscribed({ removed: [OTHER], ...failed }),
        },
        { tool: "envoy_unsubscribe", topics: [OTHER], end: unsubscribed({}) },
      ];
    },
  },
  {
    name: "a held role's own topic stays",
    state: "messages on",
    role: ROLE,
    steps: ({ inbox }) => [
      { tool: "envoy_unsubscribe", end: unsubscribed({ kept: [inbox, ROLE_TOPIC] }) },
      { tool: "envoy_subscribe", topics: [ROLE_TOPIC], end: subscribed({ added: [ROLE_TOPIC] }) },
      {
        tool: "envoy_unsubscribe",
        topics: [ROLE_TOPIC],
        end: unsubscribed({ kept: [ROLE_TOPIC] }),
      },
    ],
  },
  {
    name: "messages off refuse a subscribe alone",
    state: "messages off",
    steps: ({ inbox }) => [
      {
        tool: "envoy_subscribe",
        topics: [TOPIC],
        end: { refusal: `inbound messages are off for this session: ${NO_NATS_SERVER}` },
      },
      { tool: "envoy_unsubscribe", topics: [TOPIC], end: unsubscribed({}) },
      { tool: "envoy_unsubscribe", end: unsubscribed({ kept: [inbox] }) },
    ],
  },
  {
    name: "a session that stops refuses both, and changes nothing",
    state: "stopping",
    steps: () => {
      const refusal = "this session is stopping, so it unsubscribes nothing";
      return [
        {
          tool: "envoy_subscribe",
          topics: [OTHER],
          end: { refusal: "this session is stopping, so it subscribes to nothing" },
        },
        { tool: "envoy_unsubscribe", topics: [TOPIC], end: { refusal } },
        { tool: "envoy_unsubscribe", end: { refusal } },
      ];
    },
  },
];

const inOrder = (topics: readonly string[]): readonly string[] => [...topics].sort();

export function followAnswersConformance(
  hosts: FollowHosts,
  inRow: (body: () => Promise<unknown>) => () => Promise<unknown> = (body) => body
): void {
  test.each(CASES.map((each) => [each.name, each] as const))(
    "both subscription tools answer %s",
    async (_, { state, role, steps }) =>
      await inRow(async () => {
        const listener = new FollowListener();
        const host = await hosts[state](listener);
        try {
          if (role !== undefined) {
            expect(await host.call("envoy_role_set", { role })).toHaveProperty("answer");
          }
          const { session } = host;
          for (const step of steps({ inbox: legacyAgentSubject(session), session })) {
            const { tool, topics, fault = {}, end } = step;
            const [listed, requests] = [host.listed(), listener.requests()];
            listener.meet(fault);
            expect(await host.call(tool, topics === undefined ? {} : { topics })).toEqual(end);
            listener.meet({});
            if (step.listed !== undefined) {
              expect(inOrder(host.listed())).toEqual(inOrder(step.listed));
            }
            if (!("refusal" in end)) continue;
            expect(host.listed()).toEqual(listed);
            expect(listener.requests()).toBe(requests);
          }
        } finally {
          await host.close();
        }
      })()
  );
}
