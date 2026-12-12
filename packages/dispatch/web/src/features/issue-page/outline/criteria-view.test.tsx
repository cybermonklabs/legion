import { afterEach, describe, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError } from "../../../api/client";
import {
  ChildPlanTaskRow,
  type CriteriaTextRenderer,
  CriterionRow,
  ReadingRow,
} from "../criteria-view/CriterionRows";
import {
  type CreatedCriterion,
  type CriterionCreateAnswer,
  type CriterionCreationTransport,
  type CriterionLanding,
  canWriteCriterion,
  criterionChildrenWindow,
  criterionNodeAuthor,
  criterionWriteReducer,
  INITIAL_CRITERION_WRITE_STATE,
  projectChildPlanTasks,
  projectCriteria,
  projectReadings,
} from "../criteria-view/criteria-model";
import { WriteCriterionBox, type WriteCriterionBoxProps } from "../criteria-view/WriteCriterionBox";
import { SharedNodeRow } from "../NodeRow";
import { projectSpecItems } from "../spec-filter/spec-items";
import { projectVerificationItems } from "../verification-filter/verification-items";
import { projectConversation } from "./conversation-model";
import { neutralKindMark } from "./node-marks";
import {
  type CanonicalTreeRead,
  type OutlineNode,
  type OutlineTuple,
  type OutlineView,
  projectOutline,
} from "./outline-source";

const ISSUE = "CORE-1";
const CHILD = "CORE-2";
const ASK = `${ISSUE}/ask/a1`;
const ANSWERED = `${ISSUE}/ask/a2`;
const CRITERION = `${ISSUE}/spec#b-criterion`;
const R1 = `${ISSUE}/spec#b-r1`;
const R2 = `${ISSUE}/spec#b-r2`;
const DECISION = `${ISSUE}/spec#b-decision`;
const READING = `${ISSUE}/spec#b-reading`;
const ASK_READING = `${ISSUE}/spec#b-ask-reading`;
const CHILD_CHECK = `${CHILD}/verification-md#b-check`;
const CHILD_RESULT = `${CHILD}/result/result-one`;
const CHILD_TASK = `${CHILD}/plan-md#b-same-id`;
const OWN_TASK = `${ISSUE}/plan-md#b-same-id`;
const TIME = "2026-12-10T12:00:00Z";
const plain: CriteriaTextRenderer = (node) => <p>{node.text}</p>;
const clients: QueryClient[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) client.clear();
});

function required<T>(value: T | null | undefined): T {
  if (value == null) throw new Error("The required test item is absent.");
  return value;
}

/** Controlled domain objects exercise projections and host callbacks, not a production write
 * or a copied-owner capability pass. The browser cases own real type/version/author proof. */
function node(id: string, kind: string, fields: Partial<OutlineNode> = {}): OutlineNode {
  const block = !["ask", "comment", "message", "issue", "result"].includes(kind);
  return {
    id,
    kind: block ? "block" : kind,
    supertag: block ? kind : "",
    role: "selected",
    parent: { id: ISSUE, kind: "issue" },
    rank: null,
    author: [{ id: "alice", kind: "person" }],
    state: "settled",
    visibility: "project",
    made_at: TIME,
    attributes: {},
    text: `Whole words of ${kind}. The final sentence is retained.`,
    issue: ISSUE,
    ...fields,
  };
}

function serves(from: string, to: string): OutlineTuple {
  return { kind: "serves", from: { kind: "block", id: from }, to: { kind: "block", id: to } };
}

function domain(view: OutlineView = "graph"): CanonicalTreeRead {
  return {
    issue: ISSUE,
    converted: true,
    view,
    documents: {},
    document_nodes: [],
    cursor: null,
    remaining: 0,
    comments_before: null,
    nodes: [
      node(ASK, "ask"),
      node(ANSWERED, "ask", { ask: { answer_state: "answered", answered_by: "alice" } }),
      node(CRITERION, "criterion", { parent: { kind: "ask", id: ASK } }),
      node(R1, "requirement", { parent: { kind: "block", id: CRITERION } }),
      node(R2, "requirement", { parent: { kind: "ask", id: ASK } }),
      node(DECISION, "decision", { author: [{ id: "agent-one", kind: "session" }] }),
      node(READING, "reading", {
        parent: { kind: "block", id: DECISION },
        author: [
          { id: "writer-one", kind: "session", origin: { session_title: "Synthetic writer" } },
        ],
      }),
      node(ASK_READING, "reading", {
        parent: { kind: "ask", id: ANSWERED },
        author: [{ id: "writer-two", kind: "session" }],
      }),
      node(CHILD, "issue", { issue: CHILD, author: [] }),
      node(CHILD_CHECK, "check", {
        parent: { id: CHILD, kind: "issue" },
        issue: CHILD,
      }),
      node(CHILD_RESULT, "result", {
        parent: { id: CHILD_CHECK, kind: "block" },
        issue: CHILD,
      }),
      node(OWN_TASK, "plan_task", { block_id: "same-id" }),
      node(CHILD_TASK, "plan_task", { block_id: "same-id", issue: CHILD }),
    ],
    tuples: [
      serves(CHILD_CHECK, R1),
      serves(CHILD_CHECK, R2),
      serves(CHILD_TASK, R1),
      serves(OWN_TASK, R1),
    ],
  };
}

function draw(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  });
  clients.push(client);
  client.setQueryData(["whoami"], { kind: "user", login: "alice", event_head: "0" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  return { ...view, user: userEvent.setup() };
}

function rowIn(container: HTMLElement, id: string): HTMLElement {
  return required(
    Array.from(container.querySelectorAll<HTMLElement>("[data-node-row]")).find(
      (row) => row.dataset.nodeId === id
    )
  );
}

function dependencies() {
  return {
    transport: {
      createCriterion: jest.fn(
        async (): Promise<CriterionCreateAnswer> => ({ kind: "refused", reason: "Not accepted." })
      ),
    },
    rereadSpecAndApproval: jest.fn(async () => undefined),
    revealCriterion: jest.fn(async () => document.createElement("div")),
    onWriteOnIssue: jest.fn(),
  };
}

function composer(overrides: Partial<WriteCriterionBoxProps> = {}) {
  const deps = dependencies();
  const props: WriteCriterionBoxProps = {
    ...deps,
    focused: true,
    issueKey: ISSUE,
    ownerMode: "node",
    target: node(ASK, "ask", { text: "The target words must not become a cut summary." }),
    targetIssue: ISSUE,
    ...overrides,
  };
  return { deps, props };
}

function exchange(props: WriteCriterionBoxProps): ReactNode {
  return (
    <div aria-label="Issue" role="tree">
      <SharedNodeRow
        actions={<WriteCriterionBox {...props} />}
        allocatedFrameWidthPx={390}
        kind={neutralKindMark("ask")}
        marks={[]}
        nodeId={props.target.id}
        nodeType="ask"
        tabStop
        words={<p>{props.target.text}</p>}
      />
    </div>
  );
}

async function enterDraft(user: UserEvent, text: string) {
  await user.click(screen.getByRole("button", { name: /^Write a criterion$/ }));
  const textbox = screen.getByRole("textbox", { name: "Criterion" });
  await user.type(textbox, text);
  return textbox;
}

describe("criteria, readings and child tasks from the canonical outline", () => {
  test("CR-01: whole Criterion rows keep the real ask, comment or message, author and time", () => {
    for (const kind of ["ask", "comment", "message"]) {
      const page = domain();
      const producer = node(`${ISSUE}/${kind}/producer`, kind);
      const criterion = node(CRITERION, "criterion", {
        parent: { kind, id: producer.id },
        text: `${"Every word stays. ".repeat(100)}Last criterion sentence.`,
      });
      const source = projectOutline([{ ...page, nodes: [producer, criterion], tuples: [] }]);
      const item = required(projectCriteria(source)[0]);
      expect(item.parentId).toBe(producer.id);
      expect(item.node).toBe(criterion);
      const view = draw(
        <CriterionRow allocatedFrameWidthPx={390} item={item} level={2} renderText={plain} />
      );
      const row = rowIn(view.container, CRITERION);
      expect(row).toHaveAttribute("data-parent-id", producer.id);
      expect(row).toHaveAttribute("aria-level", "2");
      expect(row).toHaveAttribute("data-node-type", "criterion");
      expect(row.querySelector("[data-node-words]")).toHaveTextContent(criterion.text);
      expect(row.querySelector("[data-node-kind]")).toHaveTextContent("Criterion");
      expect(row.querySelector("[data-node-author]")).toHaveTextContent("alice");
      expect(row.querySelector("time")).toHaveAttribute("datetime", TIME);
      view.unmount();
    }
  });

  test("CR-02: a statement under a criterion keeps that recorded parent", () => {
    const source = projectOutline([domain()]);
    const item = required(projectCriteria(source)[0]);
    expect(item.statements.map((child) => [child.nodeId, child.parentId])).toEqual([
      [R1, CRITERION],
    ]);
    expect(required(source.nodes.get(R1)).parent?.id).not.toBe(ISSUE);
    const view = draw(
      <CriterionRow allocatedFrameWidthPx={1440} item={item} level={2} renderText={plain}>
        {item.statements.map((statement) => (
          <SharedNodeRow
            allocatedFrameWidthPx={1440}
            key={statement.placementKey}
            kind={neutralKindMark("requirement")}
            level={3}
            marks={[]}
            nodeId={statement.nodeId}
            parentId={statement.parentId}
            words={statement.node.text}
          />
        ))}
      </CriterionRow>
    );
    expect(rowIn(view.container, R1)).toHaveAttribute("data-parent-id", CRITERION);
  });

  test("CR-03: Spec counts criteria with requirements but keeps their distinct kind", () => {
    const spec = projectSpecItems(projectOutline([domain("spec")], "spec"));
    expect(spec.counts).toEqual({ criteria: 1, requirements: 2, total: 3 });
    expect(required(spec.items.find((item) => item.nodeId === CRITERION)).kindMark).toEqual(
      neutralKindMark("criterion")
    );
    expect(neutralKindMark("criterion").word).not.toMatch(/requirement/i);
  });

  test("CR-04: readings are whole agent-authored rows under decisions and answered asks", () => {
    const source = projectOutline([domain()]);
    const readings = projectReadings(source, "graph");
    expect(readings.map((item) => [item.nodeId, item.parentId])).toEqual([
      [READING, DECISION],
      [ASK_READING, ANSWERED],
    ]);
    const view = draw(
      <ReadingRow
        allocatedFrameWidthPx={390}
        item={required(readings[0])}
        level={2}
        renderText={plain}
      />
    );
    const row = rowIn(view.container, READING);
    expect(row).toHaveAttribute("data-parent-id", DECISION);
    expect(row.querySelector("[data-node-words]")).toHaveTextContent(
      required(readings[0]).node.text
    );
    expect(row.querySelector("[data-node-author]")).toHaveTextContent("Synthetic writer");
    expect(row.querySelector("[data-node-author]")).not.toHaveTextContent("alice");
    const misattributed = node("bad-reading", "reading");
    expect(criterionNodeAuthor(misattributed, true)).toBeUndefined();
  });

  test("CR-05: Decisions retains an agent decision's readings, never an answered ask's", () => {
    const source = projectOutline([domain("decisions")], "decisions");
    expect(projectReadings(source, "decisions").map((item) => item.nodeId)).toEqual([READING]);
    const personDecision: OutlineTuple = {
      kind: "decided_by",
      from: { kind: "block", id: DECISION },
      to: { kind: "person", id: "alice" },
    };
    const personSource = projectOutline([
      { ...domain("decisions"), tuples: [...domain().tuples, personDecision] },
    ]);
    expect(projectReadings(personSource, "decisions")).toEqual([]);
    const recordedPerson = {
      ...domain("decisions"),
      nodes: domain("decisions").nodes.map((item) =>
        item.id === DECISION
          ? { ...item, decision: { decided_by: { kind: "person", id: "alice" } } }
          : item
      ),
    };
    expect(projectReadings(projectOutline([recordedPerson]), "decisions")).toEqual([]);
    const view = draw(
      <div>
        {projectReadings(source, "decisions").map((item) => (
          <ReadingRow
            allocatedFrameWidthPx={1440}
            item={item}
            key={item.nodeId}
            level={2}
            renderText={plain}
          />
        ))}
      </div>
    );
    expect(view.container.querySelectorAll('[data-node-type="reading"]')).toHaveLength(1);
    expect(view.container.querySelector(`[data-parent-id="${ANSWERED}"]`)).toBeNull();
  });

  test("CR-06: one child check per served statement, with its own key and link", () => {
    const source = projectOutline([domain("verification")], "verification");
    const model = projectVerificationItems(source);
    const checks = model.statements.flatMap((statement) => statement.checks);
    expect(checks.map((check) => [check.nodeId, check.parentId])).toEqual([
      [CHILD_CHECK, R1],
      [CHILD_CHECK, R2],
    ]);
    for (const check of checks) {
      expect(check.node).toBe(required(source.nodes.get(CHILD_CHECK)));
      expect(check.childIssue).toEqual({ issueKey: CHILD, href: `/issues/${CHILD}` });
      expect(
        check.otherParents.some((parent) => parent.nodeId === (check.parentId === R1 ? R2 : R1))
      ).toBe(true);
    }
  });

  test("CR-07: Conversation omits a child result; Verification and Graph retain its record", () => {
    const conversation = projectConversation(
      projectOutline([domain("conversation")], "conversation")
    );
    expect(conversation.placements.has(CHILD_CHECK)).toBe(true);
    expect(conversation.placements.has(CHILD_RESULT)).toBe(false);
    for (const view of ["verification", "graph"] as const) {
      const source = projectOutline([domain(view)], view);
      const statement = required(
        projectVerificationItems(source).statements.find((item) => item.nodeId === R1)
      );
      const check = required(statement.checks.find((item) => item.nodeId === CHILD_CHECK));
      expect(check.results.map((result) => result.nodeId)).toEqual([CHILD_RESULT]);
      expect(check.results[0]?.node).toBe(required(source.nodes.get(CHILD_RESULT)));
    }
  });

  test("CR-08: one counted child check, no placement under the child summary", () => {
    const source = projectOutline([domain("verification")], "verification");
    const model = projectVerificationItems(source);
    expect(model.checkCount).toBe(1);
    expect(model.statements.map((statement) => [statement.nodeId, statement.checkCount])).toEqual([
      [CRITERION, 0],
      [R1, 1],
      [R2, 1],
    ]);
    expect((source.childrenByParent.get(CHILD) ?? []).map((item) => item.nodeId)).not.toContain(
      CHILD_CHECK
    );
    const conversation = projectConversation(projectOutline([domain("conversation")]));
    expect(conversation.placements.get(CHILD)?.[0]?.children).toEqual([]);
  });

  test("CR-09: child plan tasks serve this issue in Graph and retain Plan's existing order", () => {
    const page = domain();
    const second = node("CORE-3/plan-md#b-same-id", "plan_task", {
      block_id: "same-id",
      issue: "CORE-3",
    });
    const source = projectOutline([
      { ...page, nodes: [...page.nodes, second], tuples: [...page.tuples, serves(second.id, R1)] },
    ]);
    const graph = projectChildPlanTasks(source, { view: "graph" });
    expect(graph.map((task) => [task.nodeId, task.parentId])).toEqual([
      [CHILD_TASK, R1],
      [second.id, R1],
    ]);
    expect(new Set(graph.map((task) => task.identity)).size).toBe(2);
    expect(source.nodes.has(OWN_TASK)).toBe(true);
    expect(graph.every((task) => task.node.block_id === "same-id")).toBe(true);
    const plan = projectChildPlanTasks(source, {
      view: "plan",
      orderedNodeIds: [second.id, OWN_TASK, CHILD_TASK],
    });
    expect(plan.map((task) => task.nodeId)).toEqual([second.id, CHILD_TASK]);
    const view = draw(
      <div aria-label="Plan" role="tree">
        {plan.map((item) => (
          <ChildPlanTaskRow
            allocatedFrameWidthPx={390}
            item={item}
            key={item.identity}
            level={2}
            renderText={plain}
          />
        ))}
      </div>
    );
    const row = rowIn(view.container, CHILD_TASK);
    expect(row).toHaveAttribute("data-node-issue", CHILD);
    expect(within(row).getByRole("link", { name: CHILD })).toHaveAttribute(
      "href",
      `/issues/${CHILD}`
    );
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(2);
  });
});

describe("D1 native criterion write state machine", () => {
  test("CR-10 and CR-15: only a local exchange with a native node writer is eligible", () => {
    const transport = dependencies().transport;
    const input = {
      issueKey: ISSUE,
      ownerMode: "node" as const,
      targetIssue: ISSUE,
      targetKind: "ask",
      transport,
    };
    for (const targetKind of ["ask", "comment", "message"]) {
      expect(canWriteCriterion({ ...input, targetKind }).writable).toBe(true);
    }
    for (const override of [
      { ownerMode: "document" as const },
      { transport: undefined },
      { targetIssue: CHILD },
      { targetKind: "requirement" },
    ]) {
      expect(canWriteCriterion({ ...input, ...override }).writable).toBe(false);
    }
  });

  test("criterion/write-draft, write-pending, write-success and write-refused boundaries", () => {
    const draft = "  Exact criterion words.\nSecond line.  ";
    const editing = criterionWriteReducer(INITIAL_CRITERION_WRITE_STATE, { type: "open" });
    const typed = criterionWriteReducer(editing, { type: "change", draft });
    expect(typed).toEqual({ phase: "criterion/write-draft", draft });
    const pending = criterionWriteReducer(typed, { type: "submit" });
    expect(pending).toEqual({ phase: "criterion/write-pending", draft });
    for (const action of [
      { type: "submit" },
      { type: "close" },
      { type: "change", draft: "Overwrite" },
    ] as const) {
      expect(criterionWriteReducer(pending, action)).toBe(pending);
    }
    const refused = criterionWriteReducer(pending, { type: "refused", reason: "Exact refusal." });
    expect(refused).toMatchObject({
      phase: "criterion/write-refused",
      draft,
      reason: "Exact refusal.",
    });
    const succeeded = criterionWriteReducer(pending, {
      type: "succeeded",
      criterion: { nodeId: "new-criterion" },
    });
    expect(succeeded).toMatchObject({ phase: "criterion/write-success", draft: "" });
    expect(criterionWriteReducer(succeeded, { type: "refused", reason: "Late refusal" })).toBe(
      succeeded
    );
    expect(criterionWriteReducer(refused, { type: "submit" }).phase).toBe(
      "criterion/write-pending"
    );
  });

  test("CR-10 criterion/write-draft: target author and kind, not a cut of its text", async () => {
    const { props, deps } = composer();
    const { user } = draw(exchange(props));
    await enterDraft(user, "Draft stays here.");
    const form = screen.getByRole("form", { name: "Write a criterion" });
    expect(form).toHaveAttribute("data-criterion-composer");
    expect(form).toHaveTextContent("alice");
    expect(form).toHaveTextContent("ask");
    expect(form).toHaveTextContent("notifies nobody");
    expect(form).not.toHaveTextContent(props.target.text);
    expect(screen.getByRole("textbox")).toHaveFocus();
    expect(deps.transport.createCriterion).not.toHaveBeenCalled();
  });

  test("CR-11 criterion/write-pending: one typed write, exact draft, no double-submit", async () => {
    const held = Promise.withResolvers<CriterionCreateAnswer>();
    const { props, deps } = composer();
    deps.transport.createCriterion.mockImplementation(() => held.promise);
    const { user, container } = draw(exchange(props));
    const draft = "  Exact criterion words.\nA second line.  ";
    const textbox = await enterDraft(user, draft);
    const submit = screen.getByRole("button", { name: /^Write criterion$/ });
    await user.click(submit);
    expect(submit).toBeDisabled();
    expect(textbox).toHaveValue(draft);
    expect(textbox).toHaveAttribute("readonly");
    expect(screen.getByRole("form")).toHaveAttribute("aria-busy", "true");
    expect(container.querySelector("[data-criterion-write-state]")).toHaveAttribute(
      "data-criterion-write-state",
      "criterion/write-pending"
    );
    act(() => screen.getByRole<HTMLFormElement>("form").requestSubmit());
    await user.click(submit);
    expect(deps.transport.createCriterion).toHaveBeenCalledTimes(1);
    expect(deps.transport.createCriterion).toHaveBeenCalledWith({
      issueKey: ISSUE,
      parentId: ASK,
      type: "criterion",
      text: draft,
    });
    await act(async () => held.resolve({ kind: "refused", reason: "Release the held write." }));
  });

  test("CR-12: revealing a written child includes every child before it, past fifty", () => {
    const children = Array.from({ length: 75 }, (_, index) => `child-${index}`);
    expect(criterionChildrenWindow(children, "child-61")).toBe(62);
    expect(criterionChildrenWindow(children, "child-61", 70)).toBe(70);
    expect(criterionChildrenWindow(children, "unread-child")).toBe(50);
    expect(criterionChildrenWindow([], "new-child")).toBe(0);
  });

  test("CR-12/13 criterion/write-success: refreshes Spec/approval and focuses child 61", async () => {
    const saved: CreatedCriterion = { nodeId: `${ISSUE}/spec#b-new-criterion` };
    const createCriterion = jest.fn(
      async (): Promise<CriterionCreateAnswer> => ({ kind: "created", criterion: saved })
    );
    const reread = jest.fn(async () => ({ version: 8, approvalCurrent: false }));
    const revealed = jest.fn();
    const scrolled = jest.fn();
    const draft = "A criterion beyond fifty existing children.";
    function Host(): ReactNode {
      const frame = useRef<HTMLDivElement>(null);
      const [created, setCreated] = useState(false);
      const [shown, setShown] = useState(50);
      const [snapshot, setSnapshot] = useState({ version: 7, approvalCurrent: true });
      const children = Array.from({ length: 60 }, (_, index) => `${ISSUE}/spec#b-child-${index}`);
      if (created) children.push(saved.nodeId);
      const { props } = composer({
        transport: { createCriterion },
        rereadSpecAndApproval: async (issue) => {
          expect(issue).toBe(ISSUE);
          setSnapshot(await reread());
        },
        revealCriterion: async (landing: CriterionLanding) => {
          revealed(landing);
          setCreated(true);
          setShown(criterionChildrenWindow([...children, saved.nodeId], saved.nodeId));
          return waitFor(() => {
            const row = rowIn(required(frame.current), saved.nodeId);
            row.scrollIntoView = scrolled;
            return row;
          });
        },
      });
      return (
        <div ref={frame}>
          <span data-spec-version="">{snapshot.version}</span>
          {snapshot.approvalCurrent ? null : <span>Changed since</span>}
          {exchange(props)}
          {children.slice(0, shown).map((id) => (
            <CriterionRow
              allocatedFrameWidthPx={390}
              item={{
                node: node(id, "criterion", {
                  text: id === saved.nodeId ? draft : "Existing child.",
                }),
                nodeId: id,
                parentId: ASK,
                placementKey: id,
                statements: [],
              }}
              key={id}
              level={2}
              renderText={plain}
            />
          ))}
        </div>
      );
    }
    const view = draw(<Host />);
    await enterDraft(view.user, draft);
    await view.user.click(screen.getByRole("button", { name: /^Write criterion$/ }));
    await waitFor(() => expect(rowIn(view.container, saved.nodeId)).toHaveFocus());
    await waitFor(() =>
      expect(view.container.querySelector("[data-criterion-write-state]")).toHaveAttribute(
        "data-criterion-write-state",
        "criterion/write-success"
      )
    );
    expect(scrolled).toHaveBeenCalledWith({ block: "nearest" });
    expect(view.container.querySelectorAll('[data-node-type="criterion"]')).toHaveLength(61);
    expect(rowIn(view.container, saved.nodeId)).toHaveAttribute("data-parent-id", ASK);
    expect(revealed).toHaveBeenCalledWith({
      ...saved,
      issueKey: ISSUE,
      parentId: ASK,
      reason: "write",
    });
    expect(reread).toHaveBeenCalledTimes(1);
    expect(screen.getByText("Changed since")).toBeVisible();
    expect(view.container.querySelector("[data-spec-version]")).toHaveTextContent("8");
    expect(createCriterion).toHaveBeenCalledTimes(1);
    await view.user.click(screen.getByRole("button", { name: /^Write a criterion$/ }));
    expect(screen.getByRole("textbox")).toHaveValue("");
  });

  test("an acknowledged creation still focuses its row when the Spec re-read fails", async () => {
    const { props, deps } = composer();
    deps.transport.createCriterion.mockResolvedValue({
      kind: "created",
      criterion: { nodeId: "created-criterion" },
    });
    deps.rereadSpecAndApproval.mockRejectedValue(new Error("Spec read unavailable."));
    const view = draw(exchange(props));
    const createdRow = document.createElement("div");
    createdRow.tabIndex = -1;
    createdRow.dataset.nodeId = "created-criterion";
    deps.revealCriterion.mockImplementation(async () => {
      view.container.append(createdRow);
      return createdRow;
    });
    await enterDraft(view.user, "Already stored criterion.");
    await view.user.click(screen.getByRole("button", { name: /^Write criterion$/ }));
    expect(await screen.findByText(/Criterion created.*Spec read unavailable/)).toHaveAttribute(
      "role",
      "status"
    );
    expect(createdRow).toHaveFocus();
    expect(deps.transport.createCriterion).toHaveBeenCalledTimes(1);
    await view.user.click(screen.getByRole("button", { name: /^Write a criterion$/ }));
    expect(screen.getByRole("textbox")).toHaveValue("");
  });

  test("CR-14 criterion/write-refused: exact reason, kept draft, no refresh/reveal", async () => {
    const { props, deps } = composer();
    deps.transport.createCriterion.mockResolvedValue({
      kind: "refused",
      code: "CRITERION_REFUSED",
      reason: "Synthetic criterion refusal.",
    });
    const { user, container } = draw(exchange(props));
    const textbox = await enterDraft(user, "Fern preserved draft on refusal.");
    await user.click(screen.getByRole("button", { name: /^Write criterion$/ }));
    expect(await screen.findByText("Synthetic criterion refusal.")).toHaveAttribute(
      "role",
      "status"
    );
    expect(textbox).toHaveValue("Fern preserved draft on refusal.");
    expect(container.querySelector("[data-criterion-write-state]")).toHaveAttribute(
      "data-criterion-write-state",
      "criterion/write-refused"
    );
    expect(deps.rereadSpecAndApproval).not.toHaveBeenCalled();
    expect(deps.revealCriterion).not.toHaveBeenCalled();
  });

  test("CR-14: a rejected native write keeps its exact gone reason and draft", async () => {
    const { props, deps } = composer();
    deps.transport.createCriterion.mockRejectedValue(
      new ApiError(404, { error: "The target is gone.", code: "NODE_GONE" })
    );
    const { user } = draw(exchange(props));
    await enterDraft(user, "Keep these words.");
    await user.click(screen.getByRole("button", { name: /^Write criterion$/ }));
    expect(await screen.findByText("The target is gone.")).toHaveAttribute("role", "status");
    expect(screen.getByRole("textbox")).toHaveValue("Keep these words.");
    expect(screen.getByText("The target is gone.")).toHaveAttribute(
      "data-criterion-refusal",
      "NODE_GONE"
    );
  });

  test("CR-15: document mode, no transport and foreign issues have no write fallback", () => {
    const documentWrite = jest.fn();
    const deps = dependencies();
    const transport: CriterionCreationTransport = { ...deps.transport, ...{ documentWrite } };
    for (const override of [
      { ownerMode: "document" as const, transport },
      { transport: undefined },
      {
        targetIssue: CHILD,
        target: node(`${CHILD}/ask/foreign`, "ask", { issue: CHILD }),
        transport,
      },
      { target: node(`${CHILD}/ask/foreign`, "ask", { issue: CHILD }), transport },
    ]) {
      const { props } = composer({ ...deps, ...override });
      const view = draw(exchange(props));
      expect(screen.queryByRole("button", { name: /^Write a criterion$/ })).toBeNull();
      expect(screen.queryByRole("textbox")).toBeNull();
      expect(view.container.querySelector("form")).toBeNull();
      expect(deps.transport.createCriterion).not.toHaveBeenCalled();
      expect(documentWrite).not.toHaveBeenCalled();
      view.unmount();
    }
  });

  test("blank sends explain why; Escape keeps drafts; issue writing receives them", async () => {
    const { props, deps } = composer();
    const view = draw(exchange(props));
    await enterDraft(view.user, "   ");
    await view.user.click(screen.getByRole("button", { name: /^Write criterion$/ }));
    expect(await screen.findByText("Write a criterion first.")).toHaveAttribute("role", "status");
    expect(deps.transport.createCriterion).not.toHaveBeenCalled();
    await view.user.clear(screen.getByRole("textbox"));
    await view.user.type(screen.getByRole("textbox"), "A kept draft.");
    await view.user.keyboard("{Escape}");
    expect(rowIn(view.container, ASK)).toHaveFocus();
    await view.user.click(screen.getByRole("button", { name: /^Write a criterion$/ }));
    expect(screen.getByRole("textbox")).toHaveValue("A kept draft.");
    await view.user.click(screen.getByRole("button", { name: /^Write on the issue instead$/ }));
    expect(deps.onWriteOnIssue).toHaveBeenCalledWith("A kept draft.");
    expect(screen.queryByRole("textbox")).toBeNull();
  });

  test("an unfocused exchange exposes no criterion trigger", () => {
    const { props } = composer({ focused: false });
    draw(exchange(props));
    expect(screen.queryByRole("button", { name: /^Write a criterion$/ })).toBeNull();
  });
});
