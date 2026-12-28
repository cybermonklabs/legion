
for (const reopenWith of ["a", "b"] as const) {
  test(`reopening a discarded writer with build ${reopenWith} sends nothing`, async ({ playwright }) => {
    test.setTimeout(120_000);
    const { issue, id, path } = await issueFixture("Reopen the discarded writer");
    await configureWitness({ path: witnessPath(issue.key), b: "hold" });
    const profile = await mkdtemp(join(tmpdir(), "discarded-writer-"));
    const launch = () => playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
    let context: BrowserContext | undefined;
    try {
      context = await launch();
      await pin(context, "b");
      await signIn(context, "alice");
      const writer = await context.newPage();
      await openDoc(writer, path, "b");
      await pressComment(writer, unsent);
      await expect.poll(async () => (await witnessed()).length).toBe(1);
      const first = (await witnessed())[0]!;
      expect(first).toMatchObject({ upstream: "b", mode: "hold", path: witnessPath(issue.key), status: null });
      if (!first.key) throw new Error("The writer did not send an idempotency key");
      expect(transmitted(first)).toMatchObject({
        method: "POST",
        body: { body: unsent, anchor: { artifact: id, mark_id: expect.any(String) } },
      });
      const name = `dispatch.write:${first.key}`;
      await expect.poll(async () => Object.keys((await workBytes(writer, first.key!, unsent)).restart).length).toBeGreaterThan(0);
      const snapshot = await writer.evaluate((key) => Object.entries(sessionStorage).filter(
        ([name]) => name === "dispatch.tab-owner" || name.includes(key),
      ), first.key);
      expect(snapshot.map(([key]) => key)).toContain(name);
      expect(snapshot.map(([key]) => key)).toContain("dispatch.tab-owner");
      await context.close();
      context = undefined;
      expect(await listComments(issue.key, id, { process: "a" })).toEqual([]);
      expect(await witnessed()).toHaveLength(1);

      context = await launch();
      await pin(context, "a");
      await signIn(context, "alice");
      const reader = await context.newPage();
      await openDoc(reader, path, "a");
      await expect(pendingWrites(reader).getByRole("button", exact("Retry"))).toBeVisible();
      await pendingWrites(reader).getByRole("button", exact("Discard")).click();
      await expect(pendingWrites(reader).getByRole("button", exact("Retry"))).toHaveCount(0);
      await expect.poll(() => reader.evaluate((name) => Object.keys(localStorage).some((key) => key.endsWith(name)), name)).toBe(false);
      await context.close();
      context = undefined;
      expect(await witnessed()).toHaveLength(1);

      await configureWitness({ [reopenWith]: "forward" });
      context = await launch();
      await pin(context, reopenWith);
      await signIn(context, "alice");
      const reopened = await context.newPage();
      await reopened.addInitScript(({ path, snapshot }) => {
        if (location.pathname === path && sessionStorage.getItem("test.discarded-writer-restored") === null) {
          for (const [name, value] of snapshot) sessionStorage.setItem(name, value);
          sessionStorage.setItem("test.discarded-writer-restored", "yes");
        }
      }, { path, snapshot });
      await openDoc(reopened, path, reopenWith);
      expect(await reopened.evaluate(() => sessionStorage.getItem("test.discarded-writer-restored"))).toBe("yes");
      const identity = await context.request.get(`${origin}/auth/whoami`);
      expect(identity.status()).toBe(200);
      expect(await identity.json()).toMatchObject({ login: "alice" });
      const comments = await context.request.get(`${origin}${witnessPath(issue.key)}`, {
        params: { artifact: id },
      });
      expect(comments.status()).toBe(200);
      const visibleToAlice = await comments.json();
      const retryButtons = await pendingWrites(reopened).getByRole("button", exact("Retry")).count();
      const reopenedStorageBeforeClose = await reopened.evaluate((name) => sessionStorage.getItem(name), name);
      await context.close();
      context = undefined;
      const attempts = await witnessed();
      const stored = await listComments(issue.key, id, { process: "a" });
      report("discarded-session-reopened", { reopenWith, attempts, stored, visibleToAlice, retryButtons });
      expect(attempts, "discarded write does not send after the old session is restored").toEqual([{
        ...first, clientClosed: true,
      }]);
      expect(visibleToAlice, "signed-in Alice has no comment on the document").toEqual([]);
      expect(reopenedStorageBeforeClose).toBeNull();
      expect(stored, "no comment was stored by the reopened tab").toEqual([]);
      expect(retryButtons).toBe(0);
    } finally {
      await context?.close();
      await configureWitness({ finish: true });
    }
  });
}
