from pathlib import Path
import sys

source, destination = map(Path, sys.argv[1:])
text = source.read_text()


def replace_once(old, new):
    global text
    if text.count(old) != 1:
        raise ValueError(f"Expected one exact original keyed-write fixture match for {old!r}")
    text = text.replace(old, new)


replace_once(
    '''    const attempts: string[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      const write = request.method() === "PATCH" || request.method() === "POST";
      if (write && pathname.startsWith(path)) attempts.push(pathname);
    });''',
    '''    const attempts: string[] = [];
    const originalKeys: { path: string; key: string | undefined }[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      const write = request.method() === "PATCH" || request.method() === "POST";
      if (write && pathname.startsWith(path)) {
        attempts.push(pathname);
        originalKeys.push({ path: pathname, key: request.headers()["idempotency-key"] });
      }
    });''',
)
replace_once(
    '''    expect(await statusEvents(issue.key, "todo")).toEqual([]);
    expect(await eventsOf(issue.key, "comment.created")).toEqual([]);''',
    '''    expect(await statusEvents(issue.key, "todo")).toEqual([]);
    expect(await eventsOf(issue.key, "comment.created")).toEqual([]);

    const originalStatusKey = originalKeys.find((read) => read.path === path)?.key;
    expect(originalStatusKey).toEqual(expect.any(String));
    const keptName = `dispatch.write:${originalStatusKey}`;
    const kept = await page.evaluate((name) => sessionStorage.getItem(name), keptName);
    expect(JSON.parse(kept ?? "null")).toMatchObject({ key: originalStatusKey, login: "alice" });
    const statusRow = indicator.locator("li").filter({ hasText: `Not confirmed: ${issue.key} set to todo` });
    await statusRow.getByRole("button", { exact: true, name: "Discard" }).click();
    await expect(statusRow).toHaveCount(0);
    await expect.poll(() => page.evaluate((name) => sessionStorage.getItem(name), keptName)).toBeNull();
    await page.clock.runFor(30_000);
    expect(attempts).toHaveLength(spent);
    expect((await getIssue(issue.key)).status).toBe(before);
    expect(await statusEvents(issue.key, "todo")).toEqual([]);
    console.log(`keyed-original discard ${JSON.stringify({ originalStatusKey, kept, originalKeys, attemptsAfterDiscard: 0, issueStatus: before })}`);''',
)
replace_once(
    '''    expect(await getAsk(ask.id)).toMatchObject({ ask: { state: "answered" } });
    expect(await eventsOf(issue.key, "ask.answered")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): The first attempt''',
    '''    expect(await getAsk(ask.id)).toMatchObject({ ask: { state: "answered" } });
    expect(await eventsOf(issue.key, "ask.answered")).toHaveLength(1);
    console.log(`keyed-original retry ${JSON.stringify({ key, beforeRetry, wire, answers: 1 })}`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): The first attempt''',
)
replace_once(
    '''    await signingOut.getByRole("button", { name: "Sign out" }).click();
    await expect(signingOut.getByRole("link", { name: "Sign in with Google" })).toBeVisible();''',
    '''    const logout = signingOut.waitForResponse((response) => new URL(response.url()).pathname === "/auth/logout" && response.request().method() === "POST");
    await signingOut.getByRole("button", { name: "Sign out" }).click();
    expect((await logout).ok()).toBe(true);
    await expect(signingOut.getByRole("link", { name: "Sign in with Google" })).toBeVisible();''',
)
replace_once(
    '''      before.map(({ labels, status }) => ({ labels, status }))
    );
  } finally {
    await alice.close();
  }
});

for (const landed''',
    '''      before.map(({ labels, status }) => ({ labels, status }))
    );
    console.log(`keyed-original sign-out ${JSON.stringify({ logout: (await logout).status(), tabs: tabs.length, writesAfterConfirm: writes.filter(({ at }) => at >= (confirmedAt ?? 0)), issueStates: after.map(({ labels, status }) => ({ labels, status })) })}`);
  } finally {
    await alice.close();
  }
});

for (const landed''',
)
destination.write_text(text)
