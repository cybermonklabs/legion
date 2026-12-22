/**
 * The status corner's line on a document's first list the editor declined while creation is held
 * (`CreationHoldLine.tsx`, `creation-hold-line.ts`), as `ProofDocument` wires it: the editor's
 * decline shows it, naming what holds creation; it follows what the connection learns of creation
 * and goes once creation is allowed; it stays whatever the person types next; and it goes when the
 * editor closes. The page runs on the fake document runtime, whose connection's creation state a
 * row sets as an admission's word would, with the fake editor or the real one.
 */

import { beforeAll, beforeEach, expect, test } from "bun:test";
import type { CreationHoldShown } from "@legion/contracts/dispatch-api-limits";
import { type EditorView, Y } from "@legion/proof-editor/testing";
import { act, render, screen, waitFor } from "@testing-library/react";

import {
  requirementChildren,
  requirementUpdate,
  typeInRequirement,
} from "../../__tests__/creation-hold";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { CreationHoldLine } from "./CreationHoldLine";
import { creationHoldWords, type HoldingState } from "./creation-hold-words";
import { type CreateEditor, createEditor, type EditorHandle } from "./editor";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

const ROLL: Extract<CreationHoldShown, { readonly state: "held" }> = {
  daemons: [],
  hidden: false,
  roll: true,
  state: "held",
};

/** The status corner's line, as the shell mounts it. */
function line(): HTMLElement {
  return screen.getByTestId("creation-hold-line");
}

test("the line names the cause each decline was made under, and follows the cause the connection learns", async () => {
  render(<CreationHoldLine />);
  const { connections, editors, sync, view } = renderProofDocument();
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const element = line();
    expect(element.getAttribute("role")).toBe("status");
    expect(element.textContent).toBe("");
    const creation = connections[0]?.creation;
    const declined = editors[0]?.options.creationHold;
    if (creation === undefined || declined === undefined) {
      throw new Error("the page gives its editor the connection's creation hold");
    }
    expect(declined.hold).toBe(creation);
    const causes: HoldingState[] = [
      { state: "none" },
      { state: "unread" },
      ROLL,
      {
        daemons: [{ cause: "none", project: "legion" }],
        hidden: false,
        roll: false,
        state: "held",
      },
      {
        daemons: [{ cause: "below", declared: 7, project: "legion" }],
        hidden: false,
        roll: false,
        state: "held",
      },
      {
        daemons: [{ cause: "lapsed", project: "legion" }],
        hidden: false,
        roll: false,
        state: "held",
      },
      { daemons: [], hidden: true, roll: false, state: "held" },
    ];
    for (const cause of causes) {
      act(() => {
        if (cause.state !== "none") creation.learn(cause);
        declined.onDeclined(creation.current());
      });
      expect(line()).toBe(element);
      expect(element.textContent).toBe(creationHoldWords(cause));
    }
    // A connection that learns another hold after the decline changes the line to it.
    act(() => creation.learn(ROLL));
    expect(element.textContent).toBe(creationHoldWords(ROLL));
  } finally {
    view.unmount();
  }
});

test("the line stays whatever the person types next, and goes once the connection learns creation is allowed", async () => {
  render(<CreationHoldLine />);
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const views: EditorView[] = [];
  const builds: Promise<EditorHandle>[] = [];
  const realEditor: CreateEditor = (root, options) => {
    const built = createEditor(root, {
      ...options,
      onConstructed: (construction) => {
        views.push(construction.view);
        options.onConstructed?.(construction);
      },
    });
    builds.push(built);
    return built;
  };
  const { connections, sync, view } = renderProofDocument({
    fake: { ...fake, runtime: { ...fake.runtime, createEditor: realEditor } },
  });
  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    const connection = connections[0];
    if (connection === undefined) throw new Error("the page opened its connection");
    Y.applyUpdate(connection.doc, requirementUpdate());
    connection.creation.learn(ROLL);
    await sync();
    await act(async () => {
      await builds[0];
    });
    const editor = views[0];
    if (editor === undefined) throw new Error("the page built its editor");

    act(() => typeInRequirement(editor, "- "));
    expect(requirementChildren(editor)).toEqual(["paragraph"]);
    expect(line().textContent).toBe(creationHoldWords(ROLL));
    act(() => typeInRequirement(editor, "more words "));
    expect(line().textContent).toBe(creationHoldWords(ROLL));

    act(() => connection.creation.learn({ state: "allowed" }));
    expect(line().textContent).toBe("");
    act(() => typeInRequirement(editor, "- "));
    expect(requirementChildren(editor)).toContain("bullet_list");
    expect(line().textContent).toBe("");
  } finally {
    view.unmount();
  }
});

test("the line goes when the editor closes", async () => {
  render(<CreationHoldLine />);
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const { connections, editors, refuse, sync, view } = renderProofDocument({ fake });
  let unmounted = false;
  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => {
      connections[0]?.creation.learn(ROLL);
      editors[0]?.options.creationHold?.onDeclined(ROLL);
    });
    expect(line().textContent).toBe(creationHoldWords(ROLL));
    // A rebuilt close tears the editor down, and the page reads the document again.
    act(() => refuse());
    expect(editors[0]?.destroyed).toBe(true);
    expect(line().textContent).toBe("");

    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => fake.sync());
    await waitFor(() => expect(editors).toHaveLength(2));
    act(() => {
      connections[1]?.creation.learn(ROLL);
      editors[1]?.options.creationHold?.onDeclined(ROLL);
    });
    expect(line().textContent).toBe(creationHoldWords(ROLL));
    view.unmount();
    unmounted = true;
    expect(line().textContent).toBe("");
  } finally {
    if (!unmounted) view.unmount();
  }
});
