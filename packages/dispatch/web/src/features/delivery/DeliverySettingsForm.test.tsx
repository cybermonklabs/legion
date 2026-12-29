import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import {
  focusManager,
  onlineManager,
  type QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { type HeldNotifications, holdNotifications, recordCommits } from "../../__tests__/commits";

import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { focusedName, pressHeld } from "../../__tests__/held-press";
import { refusal } from "../../__tests__/kept-page";
import { boxTakes, serverTakes } from "../../__tests__/repository-rows";
import { watchScrolls } from "../../__tests__/scroll-box";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { deliverySettingsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { DeliverySettings } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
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
  queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
  inMain = false,
  outside = false,
}: {
  readonly queryClient?: QueryClient;
  readonly inMain?: boolean;
  readonly outside?: boolean;
} = {}) {
  render(
    <QueryClientProvider client={queryClient}>
      {inMain ? (
        <main>
          <section>{outside ? <button type="button">Outside</button> : null}</section>
          <section>
            <h2>Delivery timeline</h2>
            <DeliverySettingsForm />
          </section>
        </main>
      ) : (
        <DeliverySettingsForm />
      )}
    </QueryClientProvider>
  );
  return queryClient;
}

function renderStored(first: DeliverySettings) {
  const unanswered = spyOn(api, "getDeliverySettings").mockReturnValue(new Promise(() => {}));
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const read = (next: DeliverySettings) =>
    act(() => {
      queryClient.setQueryData(deliverySettingsQuery().queryKey, next);
    });
  read(first);
  renderForm({ inMain: true, queryClient });
  return {
    queryClient,
    read,
    release: () => {
      cleanup();
      queryClient.clear();
      unanswered.mockRestore();
    },
  };
}

function formSection(): HTMLElement | null {
  return screen.getByRole("heading", { name: "Delivery timeline" }).closest("section");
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

function renderHeldReread() {
  const saved: DeliverySettings = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const answer = Promise.withResolvers<DeliverySettings>();
  const reread = Promise.withResolvers<DeliverySettings>();
  const nextAnswer = Promise.withResolvers<DeliverySettings>();
  const nextReread = Promise.withResolvers<DeliverySettings>();
  const savedAgain = { ...saved, updated_at: "2026-10-09T12:00:00Z" };
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValueOnce(reread.promise)
    .mockReturnValue(nextReread.promise);
  const putDeliverySettings = spyOn(api, "putDeliverySettings")
    .mockReturnValueOnce(answer.promise)
    .mockReturnValue(nextAnswer.promise);
  const restoreFocus = emulateChromiumFocusFixup();
  const queryClient = renderForm({ inMain: true, outside: true });
  return {
    save: async (user: UserEvent, control: () => HTMLElement): Promise<HTMLElement> => {
      await screen.findByDisplayValue("acme/widgets");
      await replace(user, "Population authors", "alice, bob\n");
      const pressed = control();
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
      expect(getDeliverySettings).toHaveBeenCalledTimes(1);
      await act(async () => answer.resolve(saved));
      await waitFor(() => expect(getDeliverySettings).toHaveBeenCalledTimes(2));
      await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      return pressed;
    },
    failReread: async (beforeSettle?: () => Promise<void>): Promise<HTMLElement> => {
      expect(queryClient.getQueryState(["delivery-settings"])).toMatchObject({
        data: saved,
        fetchStatus: "fetching",
        status: "success",
      });
      await act(async () => reread.reject(new ApiError(503, { error: "the read failed" })));
      const alert = await screen.findByRole("alert");
      await beforeSettle?.();
      await afterFrameAndTasks();
      expect(alert).toHaveTextContent("Couldn't load the delivery settings.");
      expect(getDeliverySettings).toHaveBeenCalledTimes(2);
      expect(queryClient.getQueryState(["delivery-settings"])).toMatchObject({
        data: saved,
        fetchStatus: "idle",
        status: "error",
      });
      return within(alert).getByRole("button", { name: "Retry" });
    },
    saveAgainAndFailReread: async (
      user: UserEvent,
      beforeReadFails?: () => Promise<void>
    ): Promise<HTMLElement> => {
      await user.keyboard("{Enter}");
      await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
      expect(getDeliverySettings).toHaveBeenCalledTimes(2);
      expect(queryClient.isMutating()).toBe(1);
      const save = screen.getByRole("button", { name: "Save delivery settings" });
      expect(save).toHaveAttribute("aria-disabled", "true");
      expect(field("Deploy workflow")).toHaveAttribute("readonly");

      await act(async () => reread.resolve(saved));
      expect(save).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Enter}");
      expect(putDeliverySettings).toHaveBeenCalledTimes(2);

      await act(async () => nextAnswer.resolve(savedAgain));
      await waitFor(() => expect(getDeliverySettings).toHaveBeenCalledTimes(3));
      await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
      expect(field("Deploy workflow")).not.toHaveAttribute("readonly");
      expect(queryClient.getQueryState(["delivery-settings"])).toMatchObject({
        data: savedAgain,
        fetchStatus: "fetching",
        status: "success",
      });
      await beforeReadFails?.();
      await act(async () => nextReread.reject(new ApiError(503, { error: "second read failed" })));
      const alert = await screen.findByRole("alert");
      await afterFrameAndTasks();
      expect(alert).toHaveTextContent("Couldn't load the delivery settings.");
      expect(putDeliverySettings).toHaveBeenCalledTimes(2);
      expect(getDeliverySettings).toHaveBeenCalledTimes(3);
      expect(queryClient.getQueryState(["delivery-settings"])).toMatchObject({
        data: savedAgain,
        fetchStatus: "idle",
        status: "error",
      });
      return within(alert).getByRole("button", { name: "Retry" });
    },
    release: () => {
      answer.resolve(saved);
      reread.resolve(saved);
      nextAnswer.resolve(savedAgain);
      nextReread.resolve(savedAgain);
      restoreFocus();
      cleanup();
      queryClient.clear();
      getDeliverySettings.mockRestore();
      putDeliverySettings.mockRestore();
    },
  };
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

test("a box is described by its own hint, and the optional pipeline jobs by the hint they share", async () => {
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);

  try {
    renderForm();

    await screen.findByRole("button", { name: "Save delivery settings" });
    for (const label of ["Staging end-to-end job", "Staging deploy job", "PR checks roll-up job"]) {
      expect(field(label)).toHaveAccessibleDescription(
        "Leave empty if the pipeline has no such step."
      );
    }
    expect(field("Excluded repositories")).toHaveAccessibleDescription(
      "Repositories whose merged pull requests never count, as GitHub spells each owner/repo, capitals included."
    );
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
      ])
    );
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
    expect(field("PR checks roll-up job").placeholder).toBe("The PR-checks roll-up job (optional)");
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
  const form = renderStored(record);
  try {
    await replace(user, "Deploy workflow", ".github/workflows/ship.yml");
    form.read({ ...record, deploy_repo: "acme/gadgets", updated_at: "2026-10-08T12:00:00Z" });
    expect(field("Deploy workflow").value).toBe(".github/workflows/ship.yml");
    expect(field("Deploy repository").value).toBe("acme/gadgets");
  } finally {
    form.release();
  }
});

test("a list saved with a trailing line break follows the record, and shows a later writer's change", async () => {
  const user = userEvent.setup();
  const saved = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);
  const form = renderStored(record);
  try {
    await replace(user, "Population authors", "alice\nbob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
    form.read(saved);
    expect(field("Population authors").value).toBe("alice\nbob");
    form.read({
      ...saved,
      population_authors: ["alice", "bob", "carol"],
      updated_at: "2026-10-09T12:00:00Z",
    });
    expect(field("Population authors").value).toBe("alice\nbob\ncarol");
  } finally {
    form.release();
    putDeliverySettings.mockRestore();
  }
});

test("another writer's save keeps the line break a reader typed after a list's last entry", async () => {
  const user = userEvent.setup();
  const stored = { ...record, population_authors: ["alice", "bob"] };
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(stored);
  const form = renderStored(stored);
  try {
    await user.type(field("Population authors"), "{Enter}");
    expect(field("Population authors").value).toBe("alice\nbob\n");
    form.read({ ...stored, deploy_repo: "acme/gadgets", updated_at: "2026-10-08T12:00:00Z" });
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
    form.release();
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
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
    expect(field("Population authors")).not.toHaveAttribute("readonly");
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
    renderForm();
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Population authors", "alice, bob\n");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
    expect(screen.getByRole("button", { name: "Save delivery settings" })).not.toHaveAttribute(
      "aria-disabled"
    );
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
    expect(putDeliverySettings.mock.calls[1]?.[0]).toMatchObject({
      population_authors: ["alice", "bob"],
    });
    expect(field("Population authors").value).toBe("alice\nbob");
  } finally {
    await act(async () => reread.resolve(saved));
    cleanup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

test("a Save with no answer frees the draft before its read ends, and that read cannot release a second Save", async () => {
  const user = userEvent.setup();
  const first = Promise.withResolvers<DeliverySettings>();
  const second = Promise.withResolvers<DeliverySettings>();
  const reread = Promise.withResolvers<DeliverySettings>();
  const saved: DeliverySettings = {
    ...record,
    population_authors: ["alice", "bob"],
    updated_at: "2026-10-08T12:00:00Z",
  };
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValue(reread.promise);
  const putDeliverySettings = spyOn(api, "putDeliverySettings")
    .mockReturnValueOnce(first.promise)
    .mockReturnValue(second.promise);
  const queryClient = renderForm({ inMain: true });
  try {
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Population authors", "alice, bob\n");
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    await user.click(save);
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    await act(async () =>
      first.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    );
    await waitFor(() => expect(getDeliverySettings.mock.calls.length).toBeGreaterThan(1));
    await afterFrameAndTasks();
    expect(queryClient.getQueryState(["delivery-settings"])?.fetchStatus).toBe("fetching");
    expect(field("Population authors")).not.toHaveAttribute("readonly");
    expect(field("Population authors").value).toBe("alice, bob\n");
    expect(save).not.toHaveAttribute("aria-disabled");

    await user.type(field("Population authors"), "carol");
    expect(field("Population authors").value).toBe("alice, bob\ncarol");
    await user.click(save);
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(2));
    expect(putDeliverySettings.mock.calls[1]?.[0]).toMatchObject({
      population_authors: ["alice", "bob", "carol"],
    });
    expect(queryClient.isMutating()).toBe(1);

    await act(async () => reread.resolve(saved));
    expect(field("Population authors").value).toBe("alice, bob\ncarol");
    expect(field("Population authors")).toHaveAttribute("readonly");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.click(save);
    act(() => save.closest("form")?.requestSubmit());
    await afterFrameAndTasks();
    expect(putDeliverySettings).toHaveBeenCalledTimes(2);
    expect(save).toHaveAttribute("aria-disabled", "true");
  } finally {
    first.resolve(saved);
    second.resolve({ ...saved, population_authors: ["alice", "bob", "carol"] });
    reread.resolve(saved);
    cleanup();
    queryClient.clear();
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
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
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
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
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
  const stored = { ...record, population_authors: ["alice", "bob"] };
  const message =
    "the GitHub App is not installed on acme/widgets: its token cannot read acme/widgets";
  const putDeliverySettings = spyOn(api, "putDeliverySettings")
    .mockRejectedValueOnce(new ApiError(409, { code: "DELIVERY_SETTINGS_ACCESS", error: message }))
    .mockResolvedValue(stored);
  const form = renderStored(stored);
  try {
    await user.type(field("Population authors"), "{Enter}");
    await replace(user, "Deploy workflow", ".github/workflows/ship.yml");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    expect((await screen.findByRole("alert")).textContent).toBe(message);
    form.read({ ...stored, excluded_repos: ["acme/dojo"], updated_at: "2026-10-08T12:00:00Z" });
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
    form.release();
    putDeliverySettings.mockRestore();
  }
});

test("a record that arrives while the save is out keeps a list's trailing line break until the save lands", async () => {
  const user = userEvent.setup();
  const stored = { ...record, population_authors: ["alice", "bob"] };
  const answer = Promise.withResolvers<DeliverySettings>();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const form = renderStored(stored);
  try {
    await user.type(field("Population authors"), "{Enter}");
    await user.click(screen.getByRole("button", { name: "Save delivery settings" }));
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    const other = { ...stored, excluded_repos: ["acme/dojo"], updated_at: "2026-10-08T12:00:00Z" };
    form.read(other);
    expect(field("Population authors").value).toBe("alice\nbob\n");
    answer.resolve({ ...other, updated_at: "2026-10-08T12:00:01Z" });
    await waitFor(() => expect(field("Population authors").value).toBe("alice\nbob"));
  } finally {
    form.release();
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

test("a held Save keeps the keyboard focus, and a press or a submit while it is held sends nothing", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySettings>();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const restoreFocus = emulateChromiumFocusFixup();
  const form = renderStored(record);
  try {
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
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
    answer.resolve(record);
    form.release();
    putDeliverySettings.mockRestore();
  }
});

test("Enter in the Deploy workflow box submits, and the box keeps the focus through the hold", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySettings>();
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const form = renderStored(record);
  try {
    const box = field("Deploy workflow");
    await pressHeld(user, box, {
      name: "Deploy workflow",
      sent: () => putDeliverySettings.mock.calls.length,
    });
    expect(box.readOnly).toBe(true);
  } finally {
    answer.resolve(record);
    form.release();
    putDeliverySettings.mockRestore();
  }
});

test("a Save with no answer keeps its press through an offline refresh and hands focus to Retry when that read fails", async () => {
  const online = onlineManager.isOnline();
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySettings>();
  const reread = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings")
    .mockResolvedValueOnce(record)
    .mockReturnValue(reread.promise);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const restoreFocus = emulateChromiumFocusFixup();
  renderForm({ inMain: true, queryClient: client });
  try {
    await screen.findByDisplayValue("acme/widgets");
    await replace(user, "Deploy workflow", ".github/workflows/ship.yml");
    const save = screen.getByRole("button", { name: "Save delivery settings" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
    act(() => onlineManager.setOnline(false));
    await act(async () =>
      answer.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    );
    await waitFor(() =>
      expect(client.getQueryState(["delivery-settings"])?.fetchStatus).toBe("paused")
    );
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(save).toHaveFocus();
    expect(field("Deploy workflow").value).toBe(".github/workflows/ship.yml");

    act(() => onlineManager.setOnline(true));
    await waitFor(() => expect(getDeliverySettings.mock.calls.length).toBeGreaterThan(1));
    await act(async () => reread.reject(new ApiError(503, { error: "the read failed" })));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Couldn't load the delivery settings.");
    await afterFrameAndTasks();
    const retry = within(alert).getByRole("button", { name: "Retry" });
    expect(save).not.toBeInTheDocument();
    expect(retry).toBeEnabled();
    expect(focusedName(retry, "Retry")).toBe("Retry");
  } finally {
    answer.resolve(record);
    reread.resolve(record);
    cleanup();
    client.clear();
    onlineManager.setOnline(online);
    restoreFocus();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

for (const [press, name, control, previous] of [
  [
    "on Save",
    "Save",
    () => screen.getByRole("button", { name: "Save delivery settings" }),
    "Excluded repositories",
  ],
  [
    "in the Deploy workflow box",
    "Deploy workflow",
    () => field("Deploy workflow"),
    "Deploy repository",
  ],
] as const) {
  test(`Enter ${press} that lands while an earlier read is paused keeps its press until its own refresh fails, then hands focus to Retry, and on when a later refresh answers`, async () => {
    const user = userEvent.setup();
    const saved = { ...record, updated_at: "2026-10-08T12:00:00Z" };
    const answer = Promise.withResolvers<DeliverySettings>();
    const earlier = Promise.withResolvers<DeliverySettings>();
    const own = Promise.withResolvers<DeliverySettings>();
    const getDeliverySettings = spyOn(api, "getDeliverySettings")
      .mockResolvedValueOnce(record)
      .mockRejectedValueOnce(new ApiError(503, { error: "try again" }))
      .mockReturnValueOnce(earlier.promise)
      .mockReturnValue(own.promise);
    const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(answer.promise);
    let retries = true;
    const client = new DispatchQueryClient({
      defaultOptions: {
        queries: { refetchOnWindowFocus: false, retry: () => retries, retryDelay: 5 },
      },
    });
    const settingsRead = () => client.getQueryState(["delivery-settings"])?.fetchStatus;
    const restoreFocus = emulateChromiumFocusFixup();
    renderForm({ inMain: true, queryClient: client });
    try {
      await screen.findByDisplayValue("acme/widgets");
      const pressed = control();
      act(() => pressed.focus());
      act(() => focusManager.setFocused(false));
      act(() => void client.refetchQueries({ queryKey: ["delivery-settings"] }));
      await waitFor(() => expect(settingsRead()).toBe("paused"));
      await user.keyboard("{Enter}");
      await waitFor(() => expect(putDeliverySettings).toHaveBeenCalledTimes(1));
      await act(async () => answer.resolve(saved));
      await waitFor(() => expect(pressed).not.toHaveAttribute("aria-disabled"));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(settingsRead()).toBe("paused");
      expect(pressed).toHaveFocus();

      act(() => focusManager.setFocused(true));
      await waitFor(() => expect(getDeliverySettings).toHaveBeenCalledTimes(3));
      await act(async () => earlier.resolve(saved));
      await waitFor(() => expect(getDeliverySettings).toHaveBeenCalledTimes(4));
      retries = false;
      await act(async () => own.reject(new ApiError(503, { error: "the read failed" })));
      const alert = await screen.findByRole("alert");
      await afterFrameAndTasks();
      const retry = within(alert).getByRole("button", { name: "Retry" });
      expect(pressed).not.toBeInTheDocument();
      expect(focusedName(retry, "Retry")).toBe("Retry");

      getDeliverySettings.mockResolvedValue(saved);
      await act(async () => client.invalidateQueries({ queryKey: ["delivery-settings"] }));
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(document.body).not.toHaveFocus();
    } finally {
      focusManager.setFocused(undefined);
      answer.resolve(saved);
      earlier.resolve(saved);
      own.resolve(saved);
      cleanup();
      client.clear();
      restoreFocus();
      getDeliverySettings.mockRestore();
      putDeliverySettings.mockRestore();
    }
  });

  test(`Enter ${press} keeps the focus until the save's own refresh fails, then the error's Retry has it`, async () => {
    const user = userEvent.setup();
    const form = renderHeldReread();
    try {
      const pressed = await form.save(user, control);
      expect(pressed).toBeEnabled();
      expect(focusedName(pressed, name)).toBe(name);

      const retry = await form.failReread();
      expect(pressed).not.toBeInTheDocument();
      expect(retry).toBeEnabled();
      expect(retry).not.toHaveAttribute("aria-disabled");
      expect(focusedName(retry, "Retry")).toBe("Retry");
    } finally {
      form.release();
    }
  });

  test(`a second accepted Enter ${press} after leaving and returning hands focus to Retry when its own refresh fails`, async () => {
    const user = userEvent.setup();
    const form = renderHeldReread();
    try {
      const pressed = await form.save(user, control);
      await user.tab({ shift: true });
      expect(field(previous)).toHaveFocus();
      await user.tab();
      expect(pressed).toHaveFocus();
      expect(pressed).not.toHaveAttribute("aria-disabled");

      const retry = await form.saveAgainAndFailReread(user);
      expect(pressed).not.toBeInTheDocument();
      expect(retry).toBeEnabled();
      expect(focusedName(retry, "Retry")).toBe("Retry");
    } finally {
      form.release();
    }
  });

  test(`control: a second accepted Enter ${press} without leaving hands focus to Retry when its own refresh fails`, async () => {
    const user = userEvent.setup();
    const form = renderHeldReread();
    try {
      const pressed = await form.save(user, control);
      expect(pressed).toHaveFocus();
      expect(pressed).not.toHaveAttribute("aria-disabled");

      const retry = await form.saveAgainAndFailReread(user);
      expect(pressed).not.toBeInTheDocument();
      expect(retry).toBeEnabled();
      expect(focusedName(retry, "Retry")).toBe("Retry");
    } finally {
      form.release();
    }
  });

  test(`returning ${press} without another Save hands focus to Retry when its refresh fails`, async () => {
    const user = userEvent.setup();
    const form = renderHeldReread();
    try {
      const pressed = await form.save(user, control);
      await user.tab({ shift: true });
      expect(field(previous)).toHaveFocus();
      await user.tab();
      expect(pressed).toHaveFocus();
      expect(pressed).not.toHaveAttribute("aria-disabled");

      const retry = await form.failReread();
      expect(pressed).not.toBeInTheDocument();
      expect(retry).toBeEnabled();
      expect(focusedName(retry, "Retry")).toBe("Retry");
    } finally {
      form.release();
    }
  });

  test(`leaving a second accepted Enter ${press} and returning without a third Save hands focus to Retry when its refresh fails`, async () => {
    const user = userEvent.setup();
    const form = renderHeldReread();
    try {
      const pressed = await form.save(user, control);
      await user.tab({ shift: true });
      expect(field(previous)).toHaveFocus();
      await user.tab();
      expect(pressed).toHaveFocus();

      const retry = await form.saveAgainAndFailReread(user, async () => {
        await user.tab({ shift: true });
        expect(field(previous)).toHaveFocus();
        await user.tab();
        expect(pressed).toHaveFocus();
      });
      expect(pressed).not.toBeInTheDocument();
      expect(retry).toBeEnabled();
      expect(focusedName(retry, "Retry")).toBe("Retry");
    } finally {
      form.release();
    }
  });
}

test("a reader who types on in the field they saved from is not moved to Retry when the Save's refresh fails", async () => {
  const user = userEvent.setup();
  const form = renderHeldReread();
  try {
    const pressed = await form.save(user, () => field("Deploy workflow"));
    expect(pressed).toHaveFocus();
    await user.keyboard("more");
    const retry = await form.failReread();
    expect(pressed).not.toBeInTheDocument();
    expect(focusedName(retry, "Retry")).toBe("BODY");
  } finally {
    form.release();
  }
});

test("a letter pressed in the field that is locked while it saves is no typing, so Retry gets the focus when the Save's refresh fails", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const saved = Promise.withResolvers<DeliverySettings>();
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(record);
  const putDeliverySettings = spyOn(api, "putDeliverySettings").mockReturnValue(saved.promise);
  try {
    renderForm({ inMain: true });
    await screen.findByDisplayValue("acme/widgets");
    const box = field("Deploy workflow");
    await user.click(box);
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(box.readOnly).toBe(true);
    await user.keyboard("x");
    expect(box.value).toBe(record.deploy_workflow_path);
    getDeliverySettings.mockRejectedValue(refusal());
    await act(async () => saved.resolve({ ...record, updated_at: "2026-10-10T00:00:00Z" }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    await waitFor(() => expect(retry).toHaveFocus());
  } finally {
    cleanup();
    stopFocusFixup();
    getDeliverySettings.mockRestore();
    putDeliverySettings.mockRestore();
  }
});

const SCROLLED_AWAY = {
  "the save's own read failed after it": { fails: "own", scrolls: "before" },
  "the save's own read failed, and Retry had the focus before it": {
    fails: "own",
    scrolls: "after",
  },
  "a later read failed after it": { fails: "later", scrolls: "before" },
  "a later read failed, and Retry had the focus before it": { fails: "later", scrolls: "after" },
  "no scroll, but the page above it grew": { fails: "own", scrolls: "after, by the page" },
  "the reader had pressed Retry before it": { fails: "own", scrolls: "after a press" },
  "the reader pressed Retry where it stood out of sight": {
    fails: "own",
    scrolls: "before a press",
  },
} as const;

test.each(
  Object.entries(SCROLLED_AWAY).flatMap(([order, row]) =>
    ([false, true] as const).map(
      (beside) =>
        [
          `${order}${beside ? ", with a button of another part in the window" : ""}`,
          beside,
          row,
        ] as const
    )
  )
)(
  "an error of the form out of sight gives the focus to no button that sends, and scrolls nothing: %s",
  async (_order, beside, { fails, scrolls }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const saved = { ...record, updated_at: "2026-10-10T00:00:00Z" };
    const own = Promise.withResolvers<DeliverySettings>();
    const next = Promise.withResolvers<DeliverySettings>();
    const down = () => new ApiError(503, { error: "down" });
    const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValueOnce(record);
    const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);
    const boxOf = spyOn(Element.prototype, "getBoundingClientRect");
    const ownScrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    let scrolled = false;
    const stopWatching = watchScrolls(() => {
      scrolled = true;
    });
    const byThePage = scrolls === "after, by the page";
    const scrollAway = () => {
      boxOf.mockImplementation(function (this: Element) {
        const away = this.matches("button, input, textarea, form");
        return away && !(beside && this.textContent === "Outside")
          ? new DOMRect(0, byThePage ? 1_400 : -900, 100, 40)
          : new DOMRect(0, 0, window.innerWidth, window.innerHeight);
      });
      if (byThePage) return;
      Object.defineProperty(window, "scrollY", { configurable: true, value: 900, writable: true });
      act(() => void document.dispatchEvent(new Event("scroll")));
    };
    try {
      const client = renderForm({ inMain: true, outside: true });
      await screen.findByDisplayValue("acme/widgets");
      const readAgain = () =>
        act(async () => void client.invalidateQueries({ queryKey: ["delivery-settings"] }));
      getDeliverySettings.mockReturnValueOnce(own.promise);
      act(() => field("Deploy workflow").focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(getDeliverySettings).toHaveBeenCalledTimes(2));
      await afterFrameAndTasks();
      if (scrolls.startsWith("before")) scrollAway();
      if (fails === "own") await act(async () => own.reject(down()));
      else {
        getDeliverySettings.mockRejectedValueOnce(down());
        await act(async () => own.resolve(saved));
        await afterFrameAndTasks();
        await readAgain();
      }
      const retry = await screen.findByRole("button", { name: "Retry" });
      await waitFor(() => expect(retry).toHaveFocus());
      getDeliverySettings.mockReturnValue(next.promise);
      const presses = scrolls.endsWith("a press");
      if (presses) await user.keyboard("{Enter}");
      if (scrolls.startsWith("after")) scrollAway();
      if (!presses) await readAgain();
      await waitFor(() => expect(retry).toHaveTextContent("Retrying…"));
      scrolled = false;
      await act(async () => next.resolve(saved));
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await afterFrameAndTasks();
      const outside = screen.getByRole("button", { name: "Outside" });
      if (scrolls === "after a press") expect(document.body).toHaveFocus();
      else if (byThePage && beside) expect(outside).toHaveFocus();
      else expect(formSection()).toHaveFocus();
      expect(scrolled).toBe(false);
      await user.keyboard("{Enter} ");
      expect(putDeliverySettings).toHaveBeenCalledTimes(1);
      if (document.activeElement !== formSection()) return;
      await user.tab();
      expect(field("Deploy repository")).toHaveFocus();
    } finally {
      stopWatching();
      boxOf.mockRestore();
      if (ownScrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", ownScrollY);
      cleanup();
      stopFocusFixup();
      getDeliverySettings.mockRestore();
      putDeliverySettings.mockRestore();
    }
  }
);

const BACK_IN_THE_FORM = {
  "a 503": { failure: "503", outsideTop: 100, pressed: false },
  "a 403": { failure: "403", outsideTop: 100, pressed: false },
  "a 503 and a press on Retry": { failure: "503", outsideTop: 100, pressed: true },
  "a 403 and a press on Retry": { failure: "403", outsideTop: 100, pressed: true },
  "a 503, with no other button in the window": {
    failure: "503",
    outsideTop: -900,
    pressed: false,
  },
  "a 503 and a press on Retry, with no other button in the window": {
    failure: "503",
    outsideTop: -900,
    pressed: true,
  },
} as const;

test.each(Object.entries(BACK_IN_THE_FORM))(
  "an error of the form in sight gives the focus not to the form's Save, which sends, but to the nearest button that sends nothing, else to the form's own section: %s",
  async (_order, { failure, outsideTop, pressed }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const saved = { ...record, updated_at: "2026-10-10T00:00:00Z" };
    const next = Promise.withResolvers<DeliverySettings>();
    const getDeliverySettings = spyOn(api, "getDeliverySettings")
      .mockResolvedValueOnce(record)
      .mockRejectedValueOnce(failure === "403" ? refusal() : new ApiError(503, { error: "down" }))
      .mockReturnValue(next.promise);
    const putDeliverySettings = spyOn(api, "putDeliverySettings").mockResolvedValue(saved);
    const tops: Record<string, number> = {
      Outside: outsideTop,
      Retry: 200,
      "Save delivery settings": 600,
    };
    const boxOf = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      return this.matches("button, input, textarea")
        ? new DOMRect(0, tops[this.textContent ?? ""] ?? 200, 100, 40)
        : new DOMRect(0, 0, window.innerWidth, window.innerHeight);
    });
    try {
      const client = renderForm({ inMain: true, outside: true });
      await screen.findByDisplayValue("acme/widgets");
      act(() => field("Deploy workflow").focus());
      await user.keyboard("{Enter}");
      const retry = await screen.findByRole("button", { name: "Retry" });
      await waitFor(() => expect(retry).toHaveFocus());
      if (pressed) await user.keyboard("{Enter}");
      else
        await act(async () => void client.invalidateQueries({ queryKey: ["delivery-settings"] }));
      await waitFor(() => expect(retry).toHaveTextContent("Retrying…"));
      await act(async () => next.resolve(saved));
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await afterFrameAndTasks();
      const outside = screen.getByRole("button", { name: "Outside" });
      expect(outsideTop < 0 ? formSection() : outside).toHaveFocus();
      await user.keyboard("{Enter} ");
      expect(putDeliverySettings).toHaveBeenCalledTimes(1);
      if (outsideTop > 0) return;
      expect(formSection()).toHaveAttribute("data-focus-stop");
      await user.tab();
      expect(field("Deploy repository")).toHaveFocus();
      expect(formSection()).not.toHaveAttribute("tabindex");
      expect(formSection()).not.toHaveAttribute("data-focus-stop");
    } finally {
      boxOf.mockRestore();
      cleanup();
      stopFocusFixup();
      getDeliverySettings.mockRestore();
      putDeliverySettings.mockRestore();
    }
  }
);

test("a reader whose Enter in another field saves nothing is not moved to Retry when the Save's refresh fails", async () => {
  const user = userEvent.setup();
  const form = renderHeldReread();
  try {
    await form.save(user, () => field("Deploy workflow"));
    await user.type(field("Deploy repository"), " not valid !");
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    const flushFrames = holdFrames();
    let retry: HTMLElement;
    try {
      retry = await form.failReread(flushFrames);
    } finally {
      await flushFrames();
    }
    expect(focusedName(retry, "Retry")).toBe("BODY");
  } finally {
    form.release();
  }
});

test("clicking back into a field without submitting hands focus to Retry when the first Save's refresh fails", async () => {
  const user = userEvent.setup();
  const form = renderHeldReread();
  try {
    const pressed = await form.save(user, () => field("Deploy workflow"));
    await user.tab({ shift: true });
    expect(field("Deploy repository")).toHaveFocus();
    const flushFrames = holdFrames();
    let retry: HTMLElement;
    try {
      await user.click(pressed);
      expect(pressed).toHaveFocus();
      retry = await form.failReread(flushFrames);
    } finally {
      await flushFrames();
    }
    expect(pressed).not.toBeInTheDocument();
    expect(retry).toBeEnabled();
    expect(focusedName(retry, "Retry")).toBe("Retry");
  } finally {
    form.release();
  }
});

test("guard: a reader who leaves the form by keyboard before the save's own refresh fails keeps the focus they moved", async () => {
  const user = userEvent.setup();
  const form = renderHeldReread();
  try {
    await form.save(user, () => field("Deploy workflow"));
    await user.tab({ shift: true });
    await user.tab({ shift: true });
    const outside = screen.getByRole("button", { name: "Outside" });
    expect(focusedName(outside, "Outside")).toBe("Outside");

    await form.failReread();
    expect(focusedName(outside, "Outside")).toBe("Outside");
  } finally {
    form.release();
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
