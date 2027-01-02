import { describe, expect, test } from "bun:test";

import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WATCH_TTL_MS,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamFrame,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  capAgentStreamText,
  isAgentStreamPlanFrame,
  isAgentStreamSubagentsFrame,
  type TranscriptSources,
} from "@legion/contracts";
import { AgentStreamPublisher } from "./agent-stream";

const SUBJECT = "agentstream.s1.frames";
const SEQ_START = 1_000 * 1_000;
const SOURCES: TranscriptSources = { kind: "sessions", sessions: ["ses_parent"] };

function harness() {
  const published: AgentStreamFrame[] = [];
  let clock = 1_000;
  const publisher = new AgentStreamPublisher({
    now: () => clock,
    publish: (_subject, payload) => {
      published.push(JSON.parse(payload) as AgentStreamFrame);
    },
    transcriptSources: () => SOURCES,
  });
  return {
    advance: (ms: number) => {
      clock += ms;
    },
    published,
    publisher,
  };
}

const step = (content: string, status: AgentStreamPlanEntry["status"]): AgentStreamPlanEntry => ({
  content,
  status,
});

const subagent = (
  id: string,
  state: AgentStreamSubagent["state"],
  endedAt?: number
): AgentStreamSubagent => ({
  id,
  title: `Title of ${id}`,
  state,
  ...(endedAt !== undefined && { endedAt }),
});

const kinds = (frames: readonly AgentStreamFrame[]) => frames.map(({ kind }) => kind);

describe("the session's to-do list and subagents", () => {
  test("a plan reaches a watched session at the next seq, and an equal plan publishes nothing", () => {
    const { published, publisher } = harness();
    publisher.setPlan(SUBJECT, [step("Read the code", "in_progress")]);
    expect(published).toEqual([]);

    publisher.noteViewer();
    publisher.setPlan(SUBJECT, [step("Read the code", "completed")]);
    publisher.setPlan(SUBJECT, [step("Read the code", "completed")]);
    expect(published).toEqual([
      {
        entries: [{ content: "Read the code", status: "completed" }],
        kind: "plan",
        seq: SEQ_START + 2,
        transcriptSources: SOURCES,
        v: 1,
      },
    ]);
  });

  test("an empty list of each is sent live, so a page drops the lists an earlier process left", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setPlan(SUBJECT, []);
    publisher.setSubagents(SUBJECT, []);

    expect(published).toEqual([
      { entries: [], kind: "plan", seq: SEQ_START + 1, transcriptSources: SOURCES, v: 1 },
      {
        kind: "subagents",
        seq: SEQ_START + 2,
        subagents: [],
        transcriptSources: SOURCES,
        v: 1,
      },
    ]);
  });

  test("a plan's texts are cut to the work text limit and its entries to the entry limit, the rest counted as omitted", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const long = "x".repeat(AGENT_STREAM_WORK_LIMITS.textChars + 10);
    const entries = Array.from(
      { length: AGENT_STREAM_WORK_LIMITS.planEntries + 3 },
      (_, index) => ({
        content: index === 0 ? long : `Step ${index}`,
        status: "pending" as const,
        phase: long,
        blocker: long,
      })
    );
    publisher.setPlan(SUBJECT, entries);

    const frame = published[0];
    expect(isAgentStreamPlanFrame(frame)).toBe(true);
    if (frame?.kind !== "plan") throw new Error("no plan frame");
    expect(frame.entries).toHaveLength(AGENT_STREAM_WORK_LIMITS.planEntries);
    expect(frame.omitted).toBe(3);
    const cut = capAgentStreamText(long, AGENT_STREAM_WORK_LIMITS.textChars);
    expect(cut.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
    expect(frame.entries[0]).toEqual({ blocker: cut, content: cut, phase: cut, status: "pending" });
    expect(frame.entries.at(-1)?.content).toBe(`Step ${AGENT_STREAM_WORK_LIMITS.planEntries - 1}`);
  });

  test("subagents past the limit keep the running and pending ones, then the most recently ended, in the order given", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const limit = AGENT_STREAM_WORK_LIMITS.subagents;
    const ended = Array.from({ length: limit }, (_, index) =>
      subagent(`ended-${index}`, index % 2 === 0 ? "completed" : "incomplete", 100 + index)
    );
    const active = [subagent("running", "running"), subagent("pending", "pending")];
    publisher.setSubagents(SUBJECT, [
      active[0] as AgentStreamSubagent,
      ...ended,
      active[1] as AgentStreamSubagent,
    ]);

    const frame = published[0];
    expect(isAgentStreamSubagentsFrame(frame)).toBe(true);
    if (frame?.kind !== "subagents") throw new Error("no subagents frame");
    expect(frame.omitted).toBe(2);
    expect(frame.subagents.map(({ id }) => id)).toEqual([
      "running",
      ...ended.slice(2).map(({ id }) => id),
      "pending",
    ]);
  });

  test("a subagent's texts are cut to the work text limit", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const long = "y".repeat(AGENT_STREAM_WORK_LIMITS.textChars * 2);
    publisher.setSubagents(SUBJECT, [
      {
        activity: long,
        agent: long,
        id: long,
        startedAt: 5,
        state: "running",
        title: long,
        toolCount: 3,
      },
    ]);
    const cut = capAgentStreamText(long, AGENT_STREAM_WORK_LIMITS.textChars);
    expect(published).toEqual([
      {
        kind: "subagents",
        seq: SEQ_START + 1,
        subagents: [
          {
            activity: cut,
            agent: cut,
            id: cut,
            startedAt: 5,
            state: "running",
            title: cut,
            toolCount: 3,
          },
        ],
        transcriptSources: SOURCES,
        v: 1,
      },
    ]);
  });

  test("a subagent's transcript cursor goes out whole, and one no history request takes is left out", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const tooLong = "x".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES + 1);
    publisher.setSubagents(SUBJECT, [
      { ...subagent("kept", "running"), transcriptCursor: "child.kept" },
      { ...subagent("dropped", "running"), transcriptCursor: tooLong },
    ]);
    const [frame] = published;
    expect(isAgentStreamSubagentsFrame(frame)).toBe(true);
    expect(frame?.kind === "subagents" && frame.subagents).toEqual([
      { ...subagent("kept", "running"), transcriptCursor: "child.kept" },
      subagent("dropped", "running"),
    ]);
  });

  test("a replay holds neither, and the newest of both goes out after one", () => {
    const { published, publisher } = harness();
    publisher.setPlan(SUBJECT, [step("Ship it", "pending")]);
    publisher.setSubagents(SUBJECT, [subagent("Scout", "running")]);
    publisher.noteViewer();

    expect(kinds(publisher.replay("s1").frames)).toEqual([]);
    publisher.publishWork(SUBJECT);
    publisher.publishWork(SUBJECT);
    expect(kinds(published)).toEqual(["plan", "subagents", "plan", "subagents"]);
    expect(published[2]).toEqual(published[0] as AgentStreamFrame);
  });

  test("a replay's counter covers the lists the session kept and no list that changes after it", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setPlan(SUBJECT, [step("Ship it", "pending")]);
    publisher.setSubagents(SUBJECT, [subagent("Scout", "running")]);
    const kept = published.splice(0);
    const { seq } = publisher.replay("s1");
    publisher.publishWork(SUBJECT);
    publisher.setPlan(SUBJECT, [step("Ship it", "completed")]);
    publisher.setSubagents(SUBJECT, [subagent("Scout", "completed", 5)]);

    expect(seq).toBe(SEQ_START + 2);
    expect(published.slice(0, 2)).toEqual(kept);
    expect(published.map((frame) => frame.seq > (seq ?? Infinity))).toEqual([
      false,
      false,
      true,
      true,
    ]);
  });

  test("a watch that starts again after it lapsed sends both, the empty ones too", () => {
    const { advance, published, publisher } = harness();
    publisher.noteViewer();
    publisher.setPlan(SUBJECT, [step("Ship it", "pending")]);
    publisher.setSubagents(SUBJECT, []);
    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.publishState(SUBJECT);
    expect(published).toHaveLength(2);

    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published.slice(2)).toEqual(published.slice(0, 2));
  });

  test("an unchanged subagent list publishes nothing, and an unwatched session sends neither after a replay", () => {
    const { advance, published, publisher } = harness();
    publisher.noteViewer();
    publisher.setSubagents(SUBJECT, [subagent("Scout", "running")]);
    publisher.setSubagents(SUBJECT, [subagent("Scout", "running")]);
    expect(kinds(published)).toEqual(["subagents"]);

    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.publishWork(SUBJECT);
    expect(published).toHaveLength(1);
  });

  test("a session that never set either sends neither", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    publisher.publishWork(SUBJECT);
    expect(published).toEqual([]);

    publisher.setPlan(SUBJECT, []);
    publisher.reset();
    publisher.noteViewer();
    publisher.publishWork(SUBJECT);
    expect(published).toHaveLength(1);
  });
});
