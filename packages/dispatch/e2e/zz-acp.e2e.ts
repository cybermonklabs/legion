/** Local only, never committed: the real page over real programs behind the real hub.
 *  @stack real */
import { mkdirSync, writeFileSync } from "node:fs";
import { request } from "node:http";
import { setLiveSessions } from "./agents";
import { frontLiveView } from "./live-views";
import { expect, type Page, test } from "./test";
import { signIn } from "./users";

const sockets = process.env.ACPVIEW_LOCAL_SOCKETS ?? "";
const out = process.env.ACP_OUT ?? "/tmp/acp-out";
const programs = (process.env.ACP_PROGRAMS ?? "claude,codex,omp").split(",");
const ids: Record<string, string> = {
  claude: "01a2d001-0000-7000-8000-00000000c1a0",
  codex: "01a2d001-0000-7000-8000-00000000c0de",
  omp: "01a2d001-0000-7000-8000-0000000000a1",
};

function act(program: string, path: string, body = ""): Promise<string> {
  return new Promise((resolve, reject) => {
    const sent = request(
      { method: "POST", path, socketPath: `${sockets}/${program}.control` },
      (answer) => {
        let text = "";
        answer.on("data", (part) => {
          text += part;
        });
        answer.on("end", () => resolve(text));
      }
    );
    sent.on("error", reject);
    sent.end(body);
  });
}

async function keep(page: Page, name: string): Promise<void> {
  mkdirSync(out, { recursive: true });
  await page.screenshot({ fullPage: true, path: `${out}/${name}.png` });
  writeFileSync(`${out}/${name}.txt`, await frontLiveView(page).innerText());
}

test.setTimeout(400_000);

for (const program of programs) {
  test(`${program} on the real page`, async ({ page, browser }) => {
    const id = ids[program] ?? "";
    await setLiveSessions([
      {
        capabilities: ["aside", "btw", "steer"],
        dir: `/work/${program}`,
        machine_id: "local",
        roles: [],
        session_id: id,
        title: program,
      },
    ]);
    const before = await act(program, "/prompt?by=ana@example.com", "Reply with exactly: BEFORE THE PAGE");
    await page.goto(`/agents/${id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByText("BEFORE THE PAGE").first()).toBeVisible({ timeout: 30_000 });
    await keep(page, `${program}-1-opened`);

    const other = await browser.newContext();
    await signIn(other, "bob");
    const second = await other.newPage();
    await second.goto(`/agents/${id}/live`);

    const turn = act(
      program,
      "/prompt?by=ana@example.com",
      "First write a to-do list of three steps with your to-do or plan tool, if you have one. Then run the shell command " +
        "`for i in 1 2 3 4 5; do echo line $i; sleep 1; done`, then read the file /etc/debian_version, then reply with one short " +
        "sentence about both results and mark all steps as done."
    );
    await expect(view.getByText("for i in 1 2 3").first()).toBeVisible({ timeout: 60_000 });
    await page.waitForTimeout(4000);
    await keep(page, `${program}-2-during`);
    const ended = await turn;
    await page.waitForTimeout(1500);
    await keep(page, `${program}-3-after`);

    const long = act(program, "/prompt?by=ana@example.com", "Run the shell command `echo STARTED; sleep 90; echo SLEPT` in the foreground, wait for it, and tell me its output.");
    await expect(view.getByText("sleep 90").nth(1)).toBeVisible({ timeout: 60_000 });
    await page.waitForTimeout(4000);
    await keep(page, `${program}-4-writing`);
    await act(program, "/stop");
    const stopped = await long;
    await page.waitForTimeout(1500);
    await keep(page, `${program}-5-stopped`);

    const child = await act(
      program,
      "/prompt?by=ben@example.com",
      "Start exactly one subagent with your agent or task tool whose only job is to run `echo CHILD $((6*7))` and to report it. Wait for it and tell me what it printed."
    );
    await page.waitForTimeout(1500);
    await keep(page, `${program}-6-subagent`);

    await page.reload();
    await expect(view.getByText("BEFORE THE PAGE").first()).toBeVisible({ timeout: 30_000 });
    await page.waitForTimeout(4000);
    await keep(page, `${program}-7-again`);
    await expect(view.getByText("1 subagent").first()).toBeVisible();
    await keep(second, `${program}-8-second-browser`);
    writeFileSync(`${out}/${program}-ends.txt`, [before, ended, stopped, child].join(""));
    await other.close();
  });
}
