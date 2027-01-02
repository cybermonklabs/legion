import { expect, test } from "bun:test";
import { legacyAgentSubject, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { NO_NATIVE_SERVER } from "../src/envoy-settings";
import type { FollowTool, SubscribeAnswer, UnsubscribeAnswer } from "../src/host/follow-answers";

const TOPIC = "notifications.team.deploys";
const WIDE = `${TOPIC}.>`;
const OTHER = "notifications.team.reviews";
const ROLE = "ACME.reviewer";
const ROLE_TOPIC = `${ROLE_TOPIC_PREFIX}${ROLE}`;

export const FOLLOWED_BEFORE_THE_STOP = TOPIC;

type FollowToolEnd = { readonly answer: unknown } | { readonly refusal: string };

export interface FollowHost {
  readonly session: string;
  call(tool: string, args: Readonly<Record<string, unknown>>): Promise<FollowToolEnd>;
  listed(): readonly string[] | Promise<readonly string[]>;
  close(): Promise<void>;
}

type FollowState = "messages on" | "messages off" | "stopping";

export type FollowHosts = Readonly<Record<FollowState, () => Promise<FollowHost>>>;

type StepEnd =
  | { readonly answer: SubscribeAnswer | UnsubscribeAnswer }
  | { readonly refusal: string };

interface Step {
  readonly tool: FollowTool;
  readonly topics?: readonly string[];
  readonly end: StepEnd;
  readonly listed?: readonly string[];
}

interface FollowCase {
  readonly name: string;
  readonly state: FollowState;
  readonly role?: string;
  steps(names: { readonly inbox: string }): readonly Step[];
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
        listed: [TOPIC, WIDE, OTHER],
      },
      {
        tool: "envoy_unsubscribe",
        topics: [WIDE, inbox],
        end: unsubscribed({ removed: [TOPIC, WIDE], kept: [inbox] }),
        listed: [OTHER],
      },
      { tool: "envoy_unsubscribe", topics: [WIDE], end: unsubscribed({}) },
      {
        tool: "envoy_unsubscribe",
        end: unsubscribed({ removed: [OTHER], kept: [inbox] }),
        listed: [],
      },
    ],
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
        end: { refusal: `inbound messages are off for this session: ${NO_NATIVE_SERVER}` },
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
        const host = await hosts[state]();
        try {
          if (role !== undefined) {
            expect(await host.call("envoy_role_set", { role })).toEqual({
              answer: expect.anything(),
            });
          }
          for (const step of steps({ inbox: legacyAgentSubject(host.session) })) {
            const { tool, topics, end } = step;
            const listed = await host.listed();
            expect(await host.call(tool, topics === undefined ? {} : { topics })).toEqual(end);
            if (step.listed !== undefined) {
              expect(inOrder(await host.listed())).toEqual(inOrder(step.listed));
            }
            if ("refusal" in end) expect(await host.listed()).toEqual(listed);
          }
        } finally {
          await host.close();
        }
      })()
  );
}
