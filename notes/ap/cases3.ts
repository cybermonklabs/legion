
async function readThrough(
  browser: Parameters<typeof asUser>[0],
  name: string,
  wait: number,
  hold: { beforeJoin?: number; afterJoin?: number } = {},
  typed = ""
): Promise<void> {
  const began = Date.now();
  const trail: string[] = [];
  const step = (what: string) => trail.push(`${what}@${Date.now() - began}`);
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({
    project: "GATE",
    spec: "## Acceptance\n\n1. The migration ships.\n2. The error rate stays flat.\n",
    title: "Design gate",
  });
  const artifactID = issue.primary_artifact_id;
  const requested = withOpenedAsk(await requestApproval(artifactID, {}, session));
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  let outcome = "ERROR";
  const short = (token: string | undefined) => (token ?? "none").slice(7, 13);
  const token = async () => {
    const read = (await getArtifactText(artifactID)).token;
    step(`token ${short(read)}`);
    return read;
  };
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await (await askControls(page, requested.ask.id))
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");

    const reader = await bob.newPage();
    await reader.addInitScript((held) => Object.assign(window, { apHold: held }), hold);
    await reader.addInitScript(() => {
      const seen: unknown[] = [];
      const editors: Element[] = [];
      Object.assign(window, { apSeen: seen, __dispatchEditorHandles: new WeakMap() });
      const name = (node: EventTarget | null) => {
        const element = node instanceof Element ? node : node instanceof Node ? node.parentElement : null;
        if (element === null) return String(node);
        const editor = element.closest(".ProseMirror");
        if (editor !== null && !editors.includes(editor)) editors.push(editor);
        const inside = editor === null ? "" : ` in editor ${editors.indexOf(editor)} ${(editor as HTMLElement).isContentEditable ? "writable" : "read-only"}`;
        return `${element.tagName}${inside}`;
      };
      for (const type of ["pointerdown", "mouseup", "click", "focusin", "focusout", "keydown"]) {
        addEventListener(
          type,
          (event) =>
            seen.push([
              Math.round(performance.now()),
              type,
              event instanceof KeyboardEvent ? event.key : "",
              name(event.target),
              event.defaultPrevented,
            ]),
          true
        );
      }
      document.addEventListener("selectionchange", () => {
        const selection = getSelection();
        seen.push([Math.round(performance.now()), "selection", selection?.anchorOffset, name(selection?.anchorNode ?? null)]);
      });
    });
    reader.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      step("open");
      socket.on("close", () => step("close"));
      socket.on("framesent", ({ payload }) => {
        const frame = documentFrame(payload, "page", 0, 0);
        if (frame.update === undefined || frame.sync !== "update") return;
        const keys = Y.decodeUpdate(frame.update).structs.map((struct) =>
          struct instanceof Y.Item ? (struct.parentSub ?? struct.content.constructor.name) : "gc"
        );
        step(`> ${keys.join("+")}`);
      });
      socket.on("framereceived", ({ payload }) => {
        const { status } = documentFrame(payload, "server", 0, 0);
        if (status !== undefined) step(`< ${status}`);
      });
    });
    const before = await token();
    await reader.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(reader)).toContainText("The error rate stays flat.");
    step("text");
    if (wait > 0) await sleep(wait);
    let opened = before;
    await expect
      .poll(async () => {
        opened = await token();
        return opened;
      })
      .not.toBe(before);
    step("opened");
    await documentEditor(reader).getByText("The migration ships.").click();
    step("clicked");
    for (const key of ["ArrowDown", "ArrowUp", "End", "Home"]) {
      await reader.keyboard.press(key);
    }
    step("keys");
    if (typed !== "") {
      await reader.keyboard.type(typed);
      step("typed");
      outcome = "LOST";
      await expect
        .poll(async () => (await getArtifactText(artifactID)).markdown, { timeout: 8_000 })
        .toContain(typed);
      outcome = `SAVED`;
      await token();
      return;
    }
    outcome = "STUCK";
    try {
      await expect.poll(token, { timeout: 5_000 }).not.toBe(opened);
    } catch (error) {
      const page = await documentEditor(reader).evaluate((dom) => {
        const view = window.__dispatchEditorHandles?.get(dom)?.view;
        const items: unknown[] = [];
        view?.state.doc.descendants((node) => {
          if (node.type.name === "list_item" || node.type.name === "heading") items.push(node.attrs);
        });
        return {
          active: document.activeElement?.outerHTML.slice(0, 160),
          editors: document.querySelectorAll(".ProseMirror").length,
          items,
          seen: (window as unknown as { apSeen: unknown[] }).apSeen,
          selection: view?.state.selection.toJSON(),
          shown: document.visibilityState,
          writable: view?.editable,
        };
      });
      console.log(`THLOG-PAGE ${name} ${JSON.stringify(page)}`);
      throw error;
    }
    outcome = "CHANGED";
    await sleep(SETTLED_MS);
    const artifact = await getArtifact(artifactID, { login: "alice" });
    step(`versions ${artifact.versions.length} ${artifact.approval?.state}`);
    expect(artifact.versions).toHaveLength(1);
    expect(artifact.approval).toMatchObject({ latest_version: 1, state: "approved", version: 1 });
  } finally {
    console.log(`THLOG ${name} ${outcome} ${JSON.stringify(trail)}`);
    await bob.close();
    await alice.close();
  }
}

for (let n = 0; n < 10; n++) {
  if (n < 5) {
    test(`TH case as it is ${n}`, ({ browser }) => readThrough(browser, `plain ${n}`, 0));
    test(`TH case typed before the join ${n}`, ({ browser }) =>
      readThrough(browser, `before-typed ${n}`, 0, { beforeJoin: 2_500 }, "Typed early. "));
  }
  test(`TH case held before the join ${n}`, ({ browser }) =>
    readThrough(browser, `before ${n}`, 0, { beforeJoin: 2_500 }));
  test(`TH case held after the join ${n}`, ({ browser }) =>
    readThrough(browser, `after ${n}`, 0, { afterJoin: 2_500 }));
}
