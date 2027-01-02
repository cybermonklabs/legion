import { describe, expect, test } from "bun:test";
import { T0 } from "./records-test-fixtures";
import { savedRemovals } from "./removals";
import { savedFollows } from "./saved-follows";
import {
  gap,
  list,
  MINUTE,
  news,
  type Process,
  REMOVED,
  RemovalAgent,
  removalMessage,
  World,
} from "./session-mail-host-test-fixtures";

const { eventId, named, team, topics } = REMOVED;
const UNFOLLOWS = topics.map((topic) => `unfollow ${topic}`);
const REPORT = `report ${eventId}`;

async function opened(world: World, agent: RemovalAgent): Promise<Process> {
  const process = await world.start({ removals: agent.removals });
  process.mail.removals?.start();
  await world.settle();
  return process;
}

const stateOf = async (world: World) => savedRemovals(await world.view()).get(eventId)?.state;
const savedTopics = async (world: World) => new Set(savedFollows(await world.view()).state?.topics);

describe("a person's end of a subscription on native", () => {
  test("is shown and goes to Envoy, and Dispatch hears of it once Envoy's list is without the topic", async () => {
    const world = new World(REMOVED.seed);
    const agent = new RemovalAgent(...topics, team);
    const process = await opened(world, agent);
    expect(await process.handle(removalMessage())).toBe("handled");
    expect(world.shown).toHaveLength(1);
    expect(agent.asks).toEqual(UNFOLLOWS);
    expect([...agent.followed]).toEqual([team]);
    expect(await savedTopics(world)).toEqual(new Set([team]));

    await world.pass(MINUTE);
    expect([agent.steps, agent.asks]).toEqual([["list"], UNFOLLOWS]);
    expect(await stateOf(world)).toBe("taken-out");

    const answered = agent.handed.map(({ id }) => id);
    await process.mail.host.save(news({ answered, list: list(team) }));
    await world.pass(2 * MINUTE);
    expect(agent.steps).toEqual(["list", REPORT]);
    expect(await stateOf(world)).toBe("reported");
  });

  test("a GitHub pull request removal shows without starting a turn and is reported", async () => {
    const pr = "notifications.github.acme.widgets.pr.7";
    const world = new World({
      kind: "follow-change",
      payload: {
        operation: "replace",
        topics: [pr, team],
        native: { list: { ...REMOVED.seed.payload.native.list, topics: [pr, team] } },
      },
    });
    const agent = new RemovalAgent(pr, team);
    const process = await opened(world, agent);
    expect(await process.handle(removalMessage("pr-removal", [pr]))).toBe("handled");

    expect(world.shown.map(({ startsTurn }) => startsTurn)).toEqual([false]);
    expect(agent.asks).toEqual([`unfollow ${pr}`]);
    expect([...agent.followed]).toEqual([team]);

    const answered = agent.handed.map(({ id }) => id);
    await process.mail.host.save(news({ answered, list: list(team) }));
    await world.pass(2 * MINUTE);
    expect(agent.steps).toEqual(["list", REPORT]);
  });

  test("leaves a topic alone that the agent follows again meanwhile", async () => {
    const world = new World(REMOVED.seed);
    const agent = new RemovalAgent(...topics, team);
    const process = await opened(world, agent);
    expect(await process.handle(removalMessage())).toBe("handled");
    agent.follow(...topics);
    await process.mail.change(
      topics.map((topic) => ({ topic, kind: "follow" })),
      agent.removals.handOn
    );
    await world.pass(MINUTE);
    expect(agent.steps).toEqual(["list", REPORT]);
    expect(agent.asks).toEqual([...UNFOLLOWS, ...topics.map((topic) => `follow ${topic}`)]);
    expect(await savedTopics(world)).toEqual(new Set([...topics, team]));
  });

  test("reaches Envoy at the next start where its save was the killed program's last act, and shows once", async () => {
    const world = new World(REMOVED.seed);
    const agent = new RemovalAgent(...topics, team);
    const killed = await opened(world, agent);
    world.holdWrite = (batch) => {
      if (batch.some(({ kind }) => kind === "removal"))
        world.kill = { at: world.writes + 1, when: "after" };
      return undefined;
    };
    await killed.handle(removalMessage());
    expect([killed.isAlive, agent.asks, world.shown]).toEqual([false, [], []]);

    world.holdWrite = () => undefined;
    const next = new RemovalAgent(team);
    const process = await opened(world, next);
    const { changes } = process.mail.options;
    expect(changes.map(({ kind, topic }) => `${kind} ${topic}`)).toEqual(UNFOLLOWS);
    expect(await process.handle(removalMessage())).toBe("handled");
    expect([world.shown.length, next.asks]).toEqual([1, []]);

    const answered = changes.map(({ id }) => id);
    await process.mail.host.save(news({ answered, list: list(team) }));
    await world.pass(2 * MINUTE);
    expect(next.steps).toEqual(["list", REPORT]);
  });

  test("is finished by another open process where the one that saved it is killed at once", async () => {
    const world = new World(REMOVED.seed);
    const killed = await opened(world, new RemovalAgent(...topics, team));
    const agent = new RemovalAgent(...topics, team);
    const other = await world.openBeside({ removals: agent.removals });
    world.holdWrite = (batch) => {
      if (batch.some(({ kind }) => kind === "removal"))
        world.kill = { at: world.writes + 1, when: "after" };
      return undefined;
    };
    await killed.handle(removalMessage());
    world.holdWrite = () => undefined;
    expect([killed.isAlive, other.isAlive, agent.asks]).toEqual([false, true, []]);

    expect(await other.handle(removalMessage())).toBe("handled");
    expect(agent.asks).toEqual(UNFOLLOWS);
    const answered = agent.handed.map(({ id }) => id);
    await other.mail.host.save(news({ answered, list: list(team) }));
    await world.pass(2 * MINUTE);
    expect(agent.steps).toContain(REPORT);
    expect(await stateOf(world)).toBe("reported");
  });

  test("that came while the session was away is carried out at its start, and a gap asks for more", async () => {
    const world = new World(REMOVED.seed);
    const agent = new RemovalAgent(...topics, team);
    const requested_at = new Date(T0).toISOString();
    agent.open = [{ event_id: eventId, topics: [named], requested_at }];
    const process = await opened(world, agent);
    expect([agent.asks, world.shown]).toEqual([UNFOLLOWS, []]);

    agent.open = [];
    expect(await process.handle(gap())).toBe("handled");
    expect(agent.steps).toEqual(["list", "list"]);
    await process.mail.host.save(news({ followsGone: true }));
    await world.settle();
    expect(agent.steps).toEqual(["list", "list", "list"]);
  });
});
