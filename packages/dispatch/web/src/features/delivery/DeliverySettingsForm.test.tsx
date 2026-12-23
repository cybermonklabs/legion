import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { type HeldNotifications, holdNotifications, recordCommits } from "../../__tests__/commits";

import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { seedDeliveryReads } from "../../__tests__/live-socket-harness";
import { boxTakes, serverTakes } from "../../__tests__/repository-rows";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { deliverySettingsQuery } from "../../api/queries";
import type { DeliverySettings } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS, stoppedWriteNote } from "../writes/keyed-write";
import { DeliverySettingsForm } from "./DeliverySettingsForm";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const record: DeliverySettings = {
  deploy_repo: "acme/widgets",
  deploy_workflow_path: ".github/workflows/deploy.yml",
  excluded_repos: ["acme/dojo", "acme/widgets-smoke"],
  last_error: null,
  last_event_at: null,
  last_reconcile_at: null,
  population_authors: ["octocat", "octocat-agent[bot]"],
  pr_checks_rollup_job_name: null,
  pr_checks_workflow_path: ".github/workflows/pr-checks.yml",
  production_job_names: ["widgets-release / widgets-release", "release / release"],
  production_apply_step_name: null,
  staging_apply_job_name: null,
  staging_e2e_job_name: null,
  updated_at: "2026-10-07T12:00:00Z",
  updated_by: { id: "alice@example.com", kind: "user" },
};

function renderForm({
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  inMain = false,
}: {
  readonly queryClient?: QueryClient;
  readonly inMain?: boolean;
} = {}) {
  render(
    <QueryClientProvider client={queryClient}>
      {inMain ? (
        <main>
          <DeliverySettingsForm />
        </main>
      ) : (
        <DeliverySettingsForm />
      )}
    </QueryClientProvider>
  );
  return queryClient;
}

function field(label: string): HTMLInputElement | HTMLTextAreaElement {
  return screen.getByLabelText(label) as HTMLInputElement | HTMLTextAreaElement;
}

async function fill(user: UserEvent, label: string, value: string): Promise<void> {
  await user.click(field(label));
  await user.paste(value);
}

async function replace(user: UserEvent, label: string, value: string): Promise<void> {
  const input = field(label);
  await user.clear(input);
  await user.click(input);
  await user.paste(value);
}

test("the form starts from the stored record, one list entry per line", async () => {
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);

  try {
    renderForm();

    expect(await screen.findByDisplayValue("acme/widgets")).toBeDefined();
    expect(field("Deploy workflow").value).toBe(".github/workflows/deploy.yml");
    expect(field("Production jobs").value).toBe(
      "widgets-release / widgets-release\nrelease / release"
    );
    expect(field("PR checks workflow").value).toBe(".github/workflows/pr-checks.yml");
    expect(field("Population authors").value).toBe("octocat\noctocat-agent[bot]");
    expect(field("Excluded repositories").value).toBe("acme/dojo\nacme/widgets-smoke");
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
  }
});

test("with no record the fields are empty and their placeholders say what each holds", async () => {
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(null);

  try {
    renderForm();

    await screen.findByRole("button", { name: "Save delivery settings" });
    const placeholders = [
      ["Deploy repository", "owner/repo"],
      ["Deploy workflow", ".github/workflows/<deploy>.yml"],
      ["Production jobs", "One job name per line, as a deploy run lists it"],
      ["PR checks workflow", ".github/workflows/<checks>.yml"],
      ["Population authors", "One GitHub login per line"],
      ["Excluded repositories", "One owner/repo per line"],
    ];
    for (const [label, placeholder] of placeholders) {
      const input = field(label ?? "");
      expect(input.value).toBe("");
      expect(input.placeholder).toBe(placeholder ?? "");
    }
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
  }
});

test("Save sends the fields trimmed and each list split into its entries", async () => {
  const user = userEvent.setup();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(null);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(record);

  try {
    const queryClient = renderForm();
    const reads = seedDeliveryReads(queryClient);
    const invalidate = spyOn(queryClient, "invalidateQueries");
    await screen.findByRole("button", { name: "Save delivery settings" });

    await fill(user, "Deploy repository", "acme/widgets");
    await fill(user, "Deploy workflow", ".github/workflows/deploy.yml ");
    await fill(
      user,
      "Production jobs",
      " widgets-release / widgets-release \n\nrelease / release\n"
    );
    await fill(user, "PR checks workflow", ".github/workflows/pr-checks.yml");
    await fill(user, "Population authors", " octocat\n\noctocat-agent[bot],  hubot \n");
    await fill(user, "Excluded repositories", "acme/dojo\r\n acme/widgets-smoke\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));

    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    expect(putDeliverySettings.mock.calls[0]?.[0]).toEqual({
      deploy_repo: "acme/widgets",
      deploy_workflow_path: ".github/workflows/deploy.yml",
      excluded_repos: ["acme/dojo", "acme/widgets-smoke"],
      population_authors: ["octocat", "octocat-agent[bot]", "hubot"],
      pr_checks_rollup_job_name: null,
      pr_checks_workflow_path: ".github/workflows/pr-checks.yml",
      production_job_names: ["widgets-release / widgets-release", "release / release"],
      production_apply_step_name: null,
      staging_apply_job_name: null,
      staging_e2e_job_name: null,
    });
    await waitFor(() =>
      expect(invalidate.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
        ["delivery-settings"],
        ["delivery"],
      ])
    );
    expect(queryClient.getQueryState(reads.run)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(reads.live)?.isInvalidated).toBe(false);
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("the deploy repository box takes exactly the repositories the server takes", async () => {
  const user = userEvent.setup();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(null);

  try {
    renderForm();
    await screen.findByRole("button", { name: "Save delivery settings" });
    const box = screen.getByLabelText<HTMLInputElement>("Deploy repository");
    expect(await boxTakes(user, box)).toEqual(serverTakes);
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
  }
});

test("the three optional pipeline job names round-trip, and an emptied one saves null", async () => {
  const user = userEvent.setup();
  const stored: DeliverySettings = {
    ...record,
    pr_checks_rollup_job_name: "checks-complete",
    staging_apply_job_name: "staging-release / apply",
    staging_e2e_job_name: "staging-e2e / run",
  };
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(stored);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(stored);

  try {
    renderForm();
    await screen.findByDisplayValue("acme/widgets");
    expect(field("Staging end-to-end job").value).toBe("staging-e2e / run");
    expect(field("Staging deploy job").value).toBe("staging-release / apply");
    expect(field("PR checks roll-up job").value).toBe("checks-complete");
    expect(field("Staging end-to-end job").placeholder).toBe(
      "The staging end-to-end job, as a deploy run lists it (optional)"
    );
    expect(field("Staging deploy job").placeholder).toBe("The staging deploy job (optional)");
    expect(field("PR checks roll-up job").placeholder).toBe(
      "The PR-checks roll-up job the failing-jobs table leaves out (optional)"
    );
    expect(field("Staging end-to-end job").required).toBe(false);

    await replace(user, "Staging deploy job", " staging-release / go ");
    await replace(user, "PR checks roll-up job", "   ");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));

    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    expect(putDeliverySettings.mock.calls[0]?.[0]).toMatchObject({
      pr_checks_rollup_job_name: null,
      staging_apply_job_name: "staging-release / go",
      staging_e2e_job_name: "staging-e2e / run",
    });
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("the production apply step round-trips trimmed and an empty value saves null", async () => {
  const user = userEvent.setup();
  const stored: DeliverySettings = {
    ...record,
    production_apply_step_name: "Run ./.github/actions/apply",
  };
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(stored);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(stored);

  try {
    renderForm();
    await screen.findByDisplayValue("acme/widgets");
    expect(field("Production apply step").value).toBe("Run ./.github/actions/apply");
    await replace(user, "Production apply step", " Run ./.github/actions/apply ");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    expect(putDeliverySettings.mock.calls[0]?.[0]).toMatchObject({
      production_apply_step_name: "Run ./.github/actions/apply",
    });

    await replace(user, "Production apply step", "   ");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
    expect(putDeliverySettings.mock.calls[1]?.[0]).toMatchObject({
      production_apply_step_name: null,
    });
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a required field holding only whitespace is empty, so Save is refused before any request", async () => {
  const user = userEvent.setup();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(null);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(record);
  const filled: [string, string][] = [
    ["Deploy repository", "acme/widgets"],
    ["Deploy workflow", ".github/workflows/deploy.yml"],
    ["Production jobs", "widgets-release"],
    ["PR checks workflow", ".github/workflows/pr-checks.yml"],
    ["Population authors", "octocat"],
  ];
  const blank: [string, string][] = [
    ["Deploy workflow", "   "],
    ["Production jobs", " \n\t \n"],
    ["PR checks workflow", " "],
    ["Population authors", " \n,\n  , "],
  ];

  try {
    renderForm();
    await screen.findByRole("button", { name: "Save delivery settings" });
    for (const [label, value] of filled) {
      await fill(user, label, value);
    }

    for (const [label, whitespace] of blank) {
      await replace(user, label, whitespace);
      expect(field(label).value).toBe("");
      await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
      expect(putDeliverySettings).not.toHaveBeenCalled();
      await replace(user, label, filled.find(([name]) => name === label)?.[1] ?? "");
    }

    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a refused save shows the server's message as it wrote it, and the draft stays", async () => {
  const user = userEvent.setup();
  const message =
    "the GitHub App is not installed on acme/widgets: its token cannot read acme/widgets";
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockRejectedValue(
    new ApiError(409, { code: "DELIVERY_SETTINGS_ACCESS", error: message })
  );

  try {
    renderForm();
    await screen.findByDisplayValue("acme/widgets");

    await replace(user, "Deploy repository", "acme/elsewhere");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(message);
    expect(field("Deploy repository").value).toBe("acme/elsewhere");
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("another writer's save keeps the fields the reader changed and refreshes the rest", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const form = (initial: DeliverySettings) => (
    <QueryClientProvider client={queryClient}>
      <DeliverySettingsForm initial={initial} />
    </QueryClientProvider>
  );
  const view = render(form(record));
  try {
    await replace(user, "Deploy workflow", ".github/workflows/ship.yml");
    view.rerender(
      form({ ...record, deploy_repo: "acme/gadgets", updated_at: "2026-10-08T12:00:00Z" })
    );
    expect(field("Deploy workflow").value).toBe(".github/workflows/ship.yml");
    expect(field("Deploy repository").value).toBe("acme/gadgets");
  } finally {
    cleanup();
  }
});

test("a list saved with a trailing line break follows the record, and shows a later writer's change", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const form = (initial: DeliverySettings) => (
    <QueryClientProvider client={queryClient}>
      <DeliverySettingsForm initial={initial} />
    </QueryClientProvider>
  );
  const saved = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);
  const view = render(form(record));
  try {
    await replace(user, "Population authors", "alice\nbob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    view.rerender(form(saved));
    expect(field("Population authors").value).toBe("alice\nbob");
    view.rerender(
      form({
        ...saved,
        population_authors: ["alice", "bob", "carol"],
        updated_at: "2026-10-09T12:00:00Z",
      })
    );
    expect(field("Population authors").value).toBe("alice\nbob\ncarol");
  } finally {
    cleanup();
    putDeliverySettings.mockRestore();
  }
});

test("another writer's save keeps the line break a reader typed after a list's last entry", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const form = (initial: DeliverySettings) => (
    <QueryClientProvider client={queryClient}>
      <DeliverySettingsForm initial={initial} />
    </QueryClientProvider>
  );
  const stored = { ...record, population_authors: ["alice", "bob"] };
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(stored);
  const view = render(form(stored));
  try {
    await user.type(field("Population authors"), "{Enter}");
    expect(field("Population authors").value).toBe("alice\nbob\n");
    view.rerender(
      form({ ...stored, deploy_repo: "acme/gadgets", updated_at: "2026-10-08T12:00:00Z" })
    );
    expect(field("Population authors").value).toBe("alice\nbob\n");
    await user.keyboard("carol");
    expect(field("Population authors").value).toBe("alice\nbob\ncarol");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    expect(putDeliverySettings.mock.calls[0]?.[0]).toMatchObject({
      deploy_repo: "acme/gadgets",
      population_authors: ["alice", "bob", "carol"],
    });
  } finally {
    cleanup();
    putDeliverySettings.mockRestore();
  }
});

test("text a reader types after their save landed stays as typed when the read that landing started answers", async () => {
  const user = userEvent.setup();
  const saved = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const reread = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValue(reread.promise);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);
  try {
    const queryClient = renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Population authors", "alice, bob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(field("Population authors").value).toBe("alice\nbob");
    await user.type(field("Population authors"), "\n");
    reread.resolve(saved);
    await waitFor(() =>
      expect(queryClient.getQueryState(["delivery-settings"])?.fetchStatus).toBe("idle")
    );
    expect(field("Population authors").value).toBe("alice\nbob\n");
    await user.keyboard("carol");
    expect(field("Population authors").value).toBe("alice\nbob\ncarol");
  } finally {
    reread.resolve(saved);
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a landed save whose own record never arrives follows another writer's newer record, and the next Save sends it", async () => {
  const user = userEvent.setup();
  const saved = {
    ...record,
    deploy_workflow_path: ".github/workflows/ship.yml",
    updated_at: "2026-10-08T12:00:00Z",
  };
  const theirs = {
    ...record,
    deploy_workflow_path: ".github/workflows/theirs.yml",
    updated_at: "2026-10-08T12:00:05Z",
  };
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockResolvedValue(theirs);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);

  try {
    renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Deploy workflow", ".github/workflows/ship.yml");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() =>
      expect(field("Deploy workflow").value).toBe(".github/workflows/theirs.yml")
    );
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
    expect(putDeliverySettings.mock.calls[1]?.[0]).toMatchObject({
      deploy_workflow_path: ".github/workflows/theirs.yml",
    });
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a second Save before the read a landed save started answers sends the first save's value", async () => {
  const user = userEvent.setup();
  const saved = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const reread = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValue(reread.promise);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);

  try {
    const queryClient = renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Population authors", "alice, bob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
    expect(putDeliverySettings.mock.calls[1]?.[0]).toMatchObject({
      population_authors: ["alice", "bob"],
    });
    expect(field("Population authors").value).toBe("alice\nbob");
  } finally {
    reread.resolve(saved);
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("every commit from a save's landing draws the saved value, while the form's host still passes the record before it", async () => {
  const user = userEvent.setup();
  const commits = recordCommits<null>(
    () => (screen.queryByLabelText("Population authors") as HTMLTextAreaElement | null)?.value ?? ""
  );
  const saved = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const answer = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValue(new Promise<DeliverySettings>(() => {}));
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <commits.Recorded host={null}>
        <DeliverySettingsForm />
      </commits.Recorded>
    </QueryClientProvider>
  );
  let notifications: HeldNotifications | undefined;
  try {
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Population authors", "alice, bob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    const fromLanding = commits.markAt(document, "landing");
    notifications = holdNotifications();
    document.dispatchEvent(new Event("landing"));
    await act(async () => {
      answer.resolve(saved);
      await answer.promise;
    });
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
    expect(notifications.held()).toBeGreaterThan(0);
    const drawn = fromLanding()
      .map((commit) => commit.drawn)
      .filter((value) => value !== "alice, bob\n");
    expect(drawn.length).toBeGreaterThan(0);
    expect(drawn).toEqual(drawn.map(() => "alice\nbob"));
  } finally {
    notifications?.tell();
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a landed save's fields show its answer before the read its landing started answers, and after", async () => {
  const user = userEvent.setup();
  const saved = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const reread = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValue(reread.promise);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);

  try {
    const queryClient = renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Population authors", "alice, bob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(queryClient.getQueryState(["delivery-settings"])?.fetchStatus).toBe("fetching");
    expect(field("Population authors").value).toBe("alice\nbob");
    reread.resolve(saved);
    await waitFor(() =>
      expect(queryClient.getQueryState(["delivery-settings"])?.fetchStatus).toBe("idle")
    );
    expect(field("Population authors").value).toBe("alice\nbob");
  } finally {
    reread.resolve(saved);
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a refused save keeps a list's trailing line break over another writer's record of that list", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const form = (initial: DeliverySettings) => (
    <QueryClientProvider client={queryClient}>
      <DeliverySettingsForm initial={initial} />
    </QueryClientProvider>
  );
  const stored = { ...record, population_authors: ["alice", "bob"] };
  const message =
    "the GitHub App is not installed on acme/widgets: its token cannot read acme/widgets";
  const putDeliverySettings = spyOn(api, "putDeliverySettings")
    .mockRejectedValueOnce(new ApiError(409, { code: "DELIVERY_SETTINGS_ACCESS", error: message }))
    .mockResolvedValue(stored);
  const view = render(form(stored));
  try {
    await user.type(field("Population authors"), "{Enter}");
    await replace(user, "Deploy workflow", ".github/workflows/ship.yml");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    expect((await screen.findByRole("alert")).textContent).toBe(message);
    view.rerender(
      form({ ...stored, excluded_repos: ["acme/dojo"], updated_at: "2026-10-08T12:00:00Z" })
    );
    expect(field("Population authors").value).toBe("alice\nbob\n");
    expect(field("Deploy workflow").value).toBe(".github/workflows/ship.yml");
    await user.type(field("Population authors"), "carol");
    expect(field("Population authors").value).toBe("alice\nbob\ncarol");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
    expect(putDeliverySettings.mock.calls[1]?.[0]).toMatchObject({
      population_authors: ["alice", "bob", "carol"],
    });
  } finally {
    cleanup();
    putDeliverySettings.mockRestore();
  }
});

test("a record that arrives while the save is out keeps a list's trailing line break until the save lands", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const form = (initial: DeliverySettings) => (
    <QueryClientProvider client={queryClient}>
      <DeliverySettingsForm initial={initial} />
    </QueryClientProvider>
  );
  const stored = { ...record, population_authors: ["alice", "bob"] };
  const answer = Promise.withResolvers<DeliverySettings>();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const view = render(form(stored));
  try {
    await user.type(field("Population authors"), "{Enter}");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    const other = { ...stored, excluded_repos: ["acme/dojo"], updated_at: "2026-10-08T12:00:00Z" };
    view.rerender(form(other));
    expect(field("Population authors").value).toBe("alice\nbob\n");
    answer.resolve({ ...other, updated_at: "2026-10-08T12:00:01Z" });
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
  } finally {
    cleanup();
    putDeliverySettings.mockRestore();
  }
});

test("a save the reader stopped says it may have been made, not that it failed", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockRejectedValue(
    new NetworkError("/api/v1/settings/delivery", new TypeError("Failed to fetch"))
  );
  const queryClient = renderForm();
  try {
    await screen.findByDisplayValue("acme/widgets");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await stopTheLateWrite(queryClient);
    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the delivery settings", "saved", {
        anew: "Save delivery settings sends what the form holds now.",
      })
    );
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("Save keeps the focus once the save lands and draws the stored record, and no field takes it", async () => {
  const user = userEvent.setup();
  const stored: DeliverySettings = {
    ...record,
    deploy_repo: "acme/gadgets",
    excluded_repos: ["acme/dojo", "acme/gadgets-smoke"],
    updated_at: "2026-10-08T09:00:00Z",
  };
  const answer = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const restoreFocus = emulateChromiumFocusFixup();

  try {
    const queryClient = renderForm({ inMain: true });
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Deploy repository", "acme/gadgets");
    await replace(user, "Excluded repositories", "acme/dojo, acme/gadgets-smoke");
    await user.tab();
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    expect(save).toHaveFocus();
    await user.keyboard("{Enter}");

    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).toHaveFocus();

    getDeliverySettings.mockResolvedValue(stored);
    await act(async () => answer.resolve(stored));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(save);
    expect(screen.getByRole("button", { name: "Save delivery settings" })).toBe(save);
    expect(field("Deploy repository")).not.toHaveFocus();
    expect(field("Deploy repository").value).toBe("acme/gadgets");
    expect(field("Excluded repositories").value).toBe("acme/dojo\nacme/gadgets-smoke");
  } finally {
    answer.resolve(stored);
    restoreFocus();
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a Save held while its save is out draws as one that cannot be pressed", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  try {
    renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Deploy repository", "acme/gadgets");
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    await user.click(save);
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).not.toBeDisabled();
    expect(save.className.split(/\s+/)).toEqual(
      expect.arrayContaining(["refused:cursor-not-allowed", "refused:opacity-50"])
    );
  } finally {
    answer.resolve(record);
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a held Save keeps the keyboard focus, and a press or a submit while it is held sends nothing", async () => {
  const user = userEvent.setup();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue({
    ...record,
    updated_at: "2026-10-08T09:00:00Z",
  });
  const restoreFocus = emulateChromiumFocusFixup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <main>
          <DeliverySettingsForm initial={record} />
        </main>
      </QueryClientProvider>
    );
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    await afterFrameAndTasks();
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).not.toBeDisabled();
    expect(save).toHaveFocus();

    await user.keyboard("{Enter}");
    await user.click(save);
    act(() => save.closest("form")?.requestSubmit());
    await afterFrameAndTasks();
    expect(putDeliverySettings).toHaveBeenCalledTimes(1);
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).toHaveFocus();
  } finally {
    restoreFocus();
    cleanup();
    queryClient.clear();
    putDeliverySettings.mockRestore();
  }
});

test("Enter in the Deploy workflow box submits, and the box keeps the focus through the hold", async () => {
  const user = userEvent.setup();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue({
    ...record,
    updated_at: "2026-10-08T09:00:00Z",
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <DeliverySettingsForm initial={record} />
      </QueryClientProvider>
    );
    const box = field("Deploy workflow");
    await pressHeld(user, box, {
      name: "Deploy workflow",
      sent: () => putDeliverySettings.mock.calls.length,
    });
    expect(box.readOnly).toBe(true);
  } finally {
    cleanup();
    queryClient.clear();
    putDeliverySettings.mockRestore();
  }
});

test("Save stays held, with the focus, after its save is answered and before its caller draws what it changed", async () => {
  const user = userEvent.setup();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue({
    ...record,
    updated_at: "2026-10-08T09:00:00Z",
  });
  const restoreFocus = emulateChromiumFocusFixup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <main>
          <DeliverySettingsForm initial={record} />
        </main>
      </QueryClientProvider>
    );
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    for (const _ of [0, 1, 2]) await afterFrameAndTasks();
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).toHaveFocus();
  } finally {
    restoreFocus();
    cleanup();
    queryClient.clear();
    putDeliverySettings.mockRestore();
  }
});

test("on the Delivery page, Save let go at its hold's deadline with no timeline drawn says why", async () => {
  const user = userEvent.setup();
  const saved = Promise.withResolvers<DeliverySettings>();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockImplementation(
    () => saved.promise
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <DeliverySettingsForm initial={null} />
      </QueryClientProvider>
    );
    await fill(user, "Deploy repository", "acme/widgets");
    await fill(user, "Deploy workflow", ".github/workflows/deploy.yml");
    await fill(user, "Production jobs", "widgets-release / widgets-release");
    await fill(user, "PR checks workflow", ".github/workflows/pr-checks.yml");
    await fill(user, "Population authors", "octocat");
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    jest.useFakeTimers();
    await userOnFakeClock().click(save);
    await tick(0);
    expect(putDeliverySettings).toHaveBeenCalledTimes(1);
    await act(async () => saved.resolve(record));
    await tick(0);
    expect(save).toHaveAttribute("aria-disabled", "true");

    await tick(SEND_DEADLINE_MS - 1_000);
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(screen.queryByRole("alert")).toBeNull();

    await tick(1_000);
    expect(save).not.toHaveAttribute("aria-disabled");
    expect(
      screen.queryByRole("alert")?.textContent,
      "Save let go at its deadline and said nothing of the timeline it waited for"
    ).toBe("Couldn't load the delivery timeline. Dispatch did not answer within 30 seconds.");
  } finally {
    cleanup();
    queryClient.clear();
    realClock();
    putDeliverySettings.mockRestore();
  }
});

test("a save of another tab's that the read brings fills the fields the reader did not change from the stored record, and the refusal shown goes", async () => {
  const user = userEvent.setup();
  const message =
    "the GitHub App is not installed on acme/elsewhere: its token cannot read acme/elsewhere";
  const elsewhere: DeliverySettings = {
    ...record,
    deploy_repo: "acme/gadgets",
    population_authors: ["hubot"],
    updated_at: "2026-10-08T09:00:00Z",
    updated_by: { id: "bob@example.com", kind: "user" },
  };
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockRejectedValue(
    new ApiError(409, { code: "DELIVERY_SETTINGS_ACCESS", error: message })
  );

  try {
    const queryClient = renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Deploy repository", "acme/elsewhere");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    expect((await screen.findByRole("alert")).textContent).toBe(message);

    getDeliverySettings.mockResolvedValue(elsewhere);
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: deliverySettingsQuery().queryKey });
    });

    expect(field("Deploy repository").value).toBe("acme/elsewhere");
    expect(field("Population authors").value).toBe("hubot");
    expect(field("Production jobs").value).toBe(
      "widgets-release / widgets-release\nrelease / release"
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});
