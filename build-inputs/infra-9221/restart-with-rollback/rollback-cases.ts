
test("a committed comment whose answer is lost stays pending until one same-key retry", async ({ playwright }) => {
  test.setTimeout(120_000);
  expect(["localhost", "127.0.0.1"]).toContain(new URL(origin).hostname);
  const { issue, id, path } = await issueFixture("Lost acknowledgement");
  const profile = await mkdtemp(join(tmpdir(), "restart-lost-ack-"));
  const launch = () => playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
  let first: { key: string; path: string; input: string | null } | undefined;
  let returned: number | undefined;
  const ownerContext = await launch();
  const keepAway = Promise.withResolvers<void>();
  const originalPosts: string[] = [];
  try {
    await ownerContext.route((url) => url.origin === origin && /\/comments(?:\/|$)/u.test(url.pathname), async (route) => {
      if (!isComment(route.request())) return route.fallback();
      const request = route.request();
      const key = request.headers()["idempotency-key"];
      if (!key) throw new Error("The original comment did not carry a key");
      originalPosts.push(key);
      first = { key, path: new URL(request.url()).pathname, input: request.postData() };
      returned = (await route.fetch({ maxRedirects: 0 })).status();
      await keepAway.promise;
      await route.abort().catch(() => {});
    });
    await pin(ownerContext, "b");
    await signIn(ownerContext, "alice");
    const owner = ownerContext.pages()[0] ?? await ownerContext.newPage();
    await openDoc(owner, path, "b");
    await pressComment(owner, unsent);
    await expect.poll(() => returned).toBe(201);
    expect(first).toBeDefined();
    await expect.poll(async () => (await listComments(issue.key, id, { process: "a" })).map(({ body }) => body)).toEqual([unsent]);
    expect(originalPosts).toHaveLength(1);
  } finally {
    await ownerContext.close();
    keepAway.resolve();
  }
  if (!first) throw new Error("No first request captured");
  const recoveredContext = await launch();
  const replay = await watchComments(recoveredContext);
  try {
    await pin(recoveredContext, "a");
    await signIn(recoveredContext, "alice");
    const recovered = recoveredContext.pages()[0] ?? await recoveredContext.newPage();
    await openDoc(recovered, path, "a");
    const retry = pendingWrites(recovered).getByRole("button", exact("Retry"));
    await expect(retry).toBeVisible();
    expect(replay.attempts).toEqual([]);
    await retry.click();
    await expect.poll(() => replay.attempts.length).toBe(1);
    const [attempt] = replay.attempts;
    if (!attempt) throw new Error("The recovered Retry did not send a request");
    expect({ key: attempt.key, path: attempt.path, input: attempt.input }).toEqual({
      ...first, input: JSON.parse(first.input ?? "null"),
    });
    replay.release(attempt);
    await expect.poll(() => replay.responses.length).toBe(1);
    expect(replay.responses[0]?.status).toBe(201);
    await expect(retry).toHaveCount(0);
    expect(replay.attempts).toHaveLength(1);
    const comments = await listComments(issue.key, id, { process: "a" });
    expect(comments.map(({ anchor, body }) => ({ body, quote: anchor?.quote }))).toEqual([{ body: unsent, quote }]);
    report("lost-answer-retry", { originalPosts: originalPosts.length, automaticPosts: 0, retries: replay.attempts.length, storedComments: comments.length, firstStatus: returned, retryStatus: replay.responses[0]?.status });
  } finally {
    await recoveredContext.close();
    replay.discardHeld();
  }
});

test("same login keeps a held comment through rollback and discarded work stays cleared", async ({ playwright }) => {
  test.setTimeout(120_000);
  expect(["localhost", "127.0.0.1"]).toContain(new URL(origin).hostname);
  const { issue, id, path } = await issueFixture("Discard through rollback");
  const profile = await mkdtemp(join(tmpdir(), "restart-rollback-"));
  const launch = () => playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
  const seed = await launch();
  const original = await watchComments(seed);
  let key: string | undefined;
  try {
    await pin(seed, "b");
    await signIn(seed, "alice");
    const owner = seed.pages()[0] ?? await seed.newPage();
    await openDoc(owner, path, "b");
    await pressComment(owner, unsent);
    await expect.poll(() => original.attempts.length).toBe(1);
    key = original.attempts[0]?.key;
    if (!key) throw new Error("The held write did not carry a key");
    await expect.poll(async () => Object.keys((await workBytes(owner, key!, unsent)).restart).length).toBeGreaterThan(0);
  } finally {
    await seed.close();
    original.discardHeld();
  }
  if (!key) throw new Error("No held comment to check across rollback");
  const context = await launch();
  const posts = await watchComments(context);
  try {
    await pin(context, "a");
    await signIn(context, "alice");
    let tab = context.pages()[0] ?? await context.newPage();
    await openDoc(tab, path, "a");
    const retry = () => pendingWrites(tab).getByRole("button", exact("Retry"));
    await expect(retry()).toBeVisible();
    await stopProcess("a");
    await pin(context, "b");
    const rolledBack = await context.newPage();
    await openDoc(rolledBack, path, "b");
    await expect(pendingWrites(rolledBack).getByRole("button", exact("Retry"))).toHaveCount(0);
    expect(Object.keys((await workBytes(rolledBack, key, unsent)).restart).length).toBeGreaterThan(0);
    expect(posts.attempts).toEqual([]);
    await rolledBack.close();
    await tab.close();
    await startProcess("a");
    await pin(context, "a");
    tab = await context.newPage();
    await openDoc(tab, path, "a");
    await expect(retry()).toBeVisible();
    const discard = pendingWrites(tab).getByRole("button", exact("Discard"));
    await discard.click();
    await expect(retry()).toHaveCount(0);
    await expect.poll(() => workBytes(tab, key!, unsent)).toEqual({ session: {}, restart: {} });
    await stopProcess("a");
    await pin(context, "b");
    await signIn(context, "bob");
    const bob = await context.newPage();
    await openDoc(bob, path, "b");
    await expect(pendingWrites(bob).getByRole("button", exact("Retry"))).toHaveCount(0);
    expect(await workBytes(bob, key, unsent)).toEqual({ session: {}, restart: {} });
    await bob.close();
    await tab.close();
    await startProcess("a");
    await pin(context, "a");
    await signIn(context, "alice");
    tab = await context.newPage();
    await openDoc(tab, path, "a");
    await expect(retry()).toHaveCount(0);
    expect(await workBytes(tab, key, unsent)).toEqual({ session: {}, restart: {} });
    expect(posts.attempts).toEqual([]);
    await expectNoComments(tab, issue.key, id);
    report("rollback-discard", { keptThroughRollback: true, discardedThroughRollback: true, automaticPosts: posts.attempts.length });
  } finally {
    await context.close();
    posts.discardHeld();
  }
});
