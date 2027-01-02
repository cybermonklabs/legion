
const letters = (n: number) => String.fromCharCode(65 + Math.floor(n / 26), 65 + (n % 26));

async function hiddenCase(
  browser: Parameters<typeof asUser>[0],
  name: string,
  key: string,
  held: "nothing" | "every answer" | "answer to the heading" | "answer to an edit",
  heading: boolean,
  expected: number
): Promise<void> {
  const trail: string[] = [];
  const began = Date.now();
  const step = (what: string) => trail.push(`${what}@${Date.now() - began}`);
  await createProject({ key, name: "Hidden tab" });
  const issue = await createIssue({
    project: key,
    spec: `${heading ? "# Document behind another tab\n\n" : ""}It stays connected.\n`,
    title: "Hidden document connection",
  });
  const alice = await asUser(browser, "alice");
  let outcome = "ERROR";
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const sockets = countDocumentSockets(page, issue.primary_artifact_id);
    let opened = 0;
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      const id = opened++;
      step(`open ${id}`);
      socket.on("close", () => step(`close ${id}`));
      const seen = (from: "page" | "server") => (data: { payload: string | Buffer }) => {
        const frame = documentFrame(data.payload, from, 0, id);
        if (from === "page" && (frame.sync === "step2" || frame.sync === "update")) {
          step(`> ${frame.sync} ${id}`);
        }
        if (from === "server" && frame.status !== undefined) step(`< status ${frame.status} ${id}`);
      };
      socket.on("framesent", seen("page"));
      socket.on("framereceived", seen("server"));
    });
    const transport = held === "nothing" ? undefined : await documentTransport(page);
    if (held === "every answer") transport?.holdServerFrames();
    if (held === "answer to the heading") {
      let answers = 0;
      transport?.holdServerFrames(({ status }) => status !== undefined && ++answers > 1);
    }
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("It stays connected.");
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(sockets).toBe(1);
    if (held === "answer to an edit") {
      await expect
        .poll(() => transport?.serverFrames().some(({ status }) => status !== undefined))
        .toBe(true);
      transport?.holdServerFrames();
      await typeAtEnd(page, " Kept.");
      await expect
        .poll(() => transport?.clientFrames().some(({ sync }) => sync === "update"))
        .toBe(true);
    }
    await page.evaluate(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    });
    step("hidden");
    for (let minute = 0; minute < 4; minute += 1) {
      await page.clock.fastForward(HIDDEN_TAB_TIMER_MS);
      step(`minute ${minute}`);
      await sleep(PROVIDER_ECHO_MS);
      if (minute === 0) {
        await transport?.releaseServerFrames();
        step("released");
      }
    }
    await expect(connectedDot(page)).toHaveText("connected");
    outcome = `SOCKETS ${sockets()}`;
    expect(sockets(), "the document's connections").toBe(expected);
  } finally {
    console.log(`THLOG ${name} ${outcome} ${JSON.stringify(trail)}`);
    await alice.close();
  }
}

for (let n = 0; n < 5; n++) {
  test(`TH case heading, every answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `heading-all ${n}`, `DO${letters(n)}`, "every answer", true, 2));
  test(`TH case heading, its answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `heading-own ${n}`, `DH${letters(n)}`, "answer to the heading", true, 2));
  test(`TH case no heading, every answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `bare-all ${n}`, `DB${letters(n)}`, "every answer", false, 1));
  test(`TH case no heading, an edit's answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `bare-edit ${n}`, `DE${letters(n)}`, "answer to an edit", false, 2));
}

for (const loaded of [false, true]) {
  test.describe(loaded ? "TH loaded" : "TH calm", () => {
    const burners: { kill: () => void }[] = [];
    if (loaded) {
      test.beforeAll(() => {
        for (let n = 0; n < 3; n++) burners.push(spawn("sh", ["-c", "while :; do :; done"]));
      });
      test.afterAll(() => {
        for (const burner of burners) burner.kill();
      });
    }
    for (let n = 0; n < (loaded ? 30 : 20); n++) {
      test(`TH case ${n}`, ({ browser }) =>
        hiddenCase(
          browser,
          `${loaded ? "loaded" : "calm"} ${n}`,
          `D${loaded ? "L" : "C"}${letters(n)}`,
          "nothing",
          true,
          1
        ));
    }
  });
}
