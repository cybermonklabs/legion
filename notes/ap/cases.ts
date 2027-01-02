
async function readThrough(
  browser: Parameters<typeof asUser>[0],
  name: string,
  wait: number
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
    outcome = "STUCK";
    await expect.poll(token, { timeout: 5_000 }).not.toBe(opened);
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

for (let n = 0; n < 5; n++) {
  test(`TH case waited ${n}`, ({ browser }) => readThrough(browser, `waited ${n}`, 2_000));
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
        readThrough(browser, `${loaded ? "loaded" : "calm"} ${n}`, 0));
    }
  });
}
