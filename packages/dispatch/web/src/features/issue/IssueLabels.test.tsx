import { expect, spyOn, test } from "bun:test";
import { GITHUB_ADDRESSES, githubAddressURL } from "@legion/contracts/github-addresses";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api } from "../../api/client";
import { projectLabelsQuery } from "../../api/queries";
import { IssueLabels } from "./IssueLabels";

test("a rejected create shows its error until the next keystroke clears it", async () => {
  const user = userEvent.setup();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <IssueLabels
        disabled={false}
        externalLinks={[]}
        labels={[]}
        onSave={() => Promise.resolve()}
        project="CORE"
        saving={false}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    const search = await screen.findByRole("combobox", { name: "Search or create label" });
    const tooLong = "x".repeat(41);
    await user.click(search);
    await user.paste(tooLong);
    await user.click(screen.getByRole("option", { name: `Create "${tooLong}"` }));
    expect(screen.getByText("Labels must be 1–40 characters.")).toBeTruthy();
    expect(screen.queryByRole("option", { name: tooLong })).not.toBeInTheDocument();

    await user.clear(search);
    await user.click(search);
    await user.paste("x");
    expect(screen.queryByText("Labels must be 1–40 characters.")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
  }
});

test("an open list closes with its unsaved pick when only removal is left, and the focus stays on the one button, which then opens the list of what can be removed", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(projectLabelsQuery("CORE").queryKey, ["night", "urgent"]);
  const saves: string[][] = [];
  const drawn = (removeOnly: boolean) => (
    <QueryClientProvider client={queryClient}>
      <IssueLabels
        disabled={false}
        externalLinks={[]}
        labels={["night"]}
        onSave={(labels) => {
          saves.push(labels);
          return Promise.resolve();
        }}
        project="CORE"
        removeOnly={removeOnly}
        saving={false}
      />
    </QueryClientProvider>
  );
  const view = render(drawn(false));

  try {
    const button = screen.getByRole("button", { name: "Edit labels" });
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("option", { name: "urgent" });
    await user.keyboard("urgent{Enter}");
    expect(screen.getByRole("option", { name: "urgent" })).toHaveAttribute("aria-selected", "true");

    view.rerender(drawn(true));
    await waitFor(() => expect(screen.queryByRole("option")).toBeNull());
    expect(button).toHaveFocus();
    expect(saves).toEqual([]);

    await user.keyboard("{Enter}");
    expect(await screen.findByRole("option", { name: "night" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "urgent" })).toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
  }
});

const ownRepo = `o/${"r".repeat(36)}`;
const ownRepoLabel = `repo:${ownRepo}`;
const ownRepoLinks = [{ kind: "github_issue", url: `https://github.com/${ownRepo}/issues/1` }];
const twentyLabels = Array.from({ length: 20 }, (_, index) => `area-${index + 1}`);

function renderImportedIssue(projectLabels: string[]) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  queryClient.setQueryData(projectLabelsQuery("CORE").queryKey, projectLabels);
  const saves: string[][] = [];
  const view = render(
    <QueryClientProvider client={queryClient}>
      <IssueLabels
        disabled={false}
        externalLinks={ownRepoLinks}
        labels={[ownRepoLabel, ...twentyLabels]}
        onSave={(labels) => {
          saves.push(labels);
          return Promise.resolve();
        }}
        project="CORE"
        saving={false}
      />
    </QueryClientProvider>
  );
  return { saves, view };
}

test("an issue's own long repo: label counts toward neither limit and is saved back unchanged", async () => {
  const user = userEvent.setup();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const { saves, view } = renderImportedIssue([]);

  try {
    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    const search = await screen.findByRole("combobox", { name: "Search or create label" });
    expect(screen.getByRole("option", { name: ownRepoLabel })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    await user.click(screen.getByRole("option", { name: "area-20" }));
    await user.click(search);
    await user.paste("triaged");
    await user.click(screen.getByRole("option", { name: 'Create "triaged"' }));
    expect(screen.queryByText("An issue can have at most 20 labels.")).not.toBeInTheDocument();
    expect(screen.getByRole("option", { name: "triaged" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    await user.click(search);
    await user.paste("one-too-many");
    await user.click(screen.getByRole("option", { name: 'Create "one-too-many"' }));
    expect(screen.getByText("An issue can have at most 20 labels.")).toBeTruthy();
    expect(screen.queryByRole("option", { name: "one-too-many" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    expect(saves).toEqual([[ownRepoLabel, ...twentyLabels.slice(0, 19), "triaged"]]);
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
  }
});

test("another issue's long repo: label is not offered, and typed it is refused as too long", async () => {
  const user = userEvent.setup();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const otherRepoLabel = `repo:o/${"s".repeat(36)}`;
  const { view } = renderImportedIssue([otherRepoLabel, "frontend"]);

  try {
    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    const search = await screen.findByRole("combobox", { name: "Search or create label" });
    expect(screen.getByRole("option", { name: "frontend" })).toBeDefined();
    expect(screen.queryByRole("option", { name: otherRepoLabel })).not.toBeInTheDocument();

    await user.click(search);
    await user.paste(otherRepoLabel);
    await user.click(screen.getByRole("option", { name: `Create "${otherRepoLabel}"` }));
    expect(screen.getByText("Labels must be 1–40 characters.")).toBeTruthy();
    expect(screen.queryByRole("option", { name: otherRepoLabel })).not.toBeInTheDocument();
    expect(getProjectLabels).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
  }
});

test("another issue's short repo: label picked beside the 20 others is refused as a 21st label", async () => {
  const user = userEvent.setup();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const { saves, view } = renderImportedIssue(["repo:o/short"]);

  try {
    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    await screen.findByRole("combobox", { name: "Search or create label" });
    await user.click(screen.getByRole("option", { name: "repo:o/short" }));
    expect(screen.getByText("An issue can have at most 20 labels.")).toBeTruthy();
    expect(screen.getByRole("option", { name: "repo:o/short" })).toHaveAttribute(
      "aria-selected",
      "false"
    );

    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    expect(saves).toEqual([]);
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
  }
});

async function pickTwentyFirstLabel(repoLabel: string, link: string) {
  const user = userEvent.setup();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  queryClient.setQueryData(projectLabelsQuery("CORE").queryKey, ["triaged"]);
  const view = render(
    <QueryClientProvider client={queryClient}>
      <IssueLabels
        disabled={false}
        externalLinks={[{ kind: "url", url: link }]}
        labels={[repoLabel, ...twentyLabels.slice(0, 19)]}
        onSave={() => Promise.resolve()}
        project="CORE"
        saving={false}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Edit labels" }));
    await screen.findByRole("combobox", { name: "Search or create label" });
    await user.click(screen.getByRole("option", { name: "triaged" }));
    return {
      refused: screen.queryByText("An issue can have at most 20 labels.") !== null,
      selected: screen.getByRole("option", { name: "triaged" }).getAttribute("aria-selected"),
    };
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
  }
}

const numberStartsWithZero = /^https:\/\/github\.com\/o\/r\/issues\/0[0-9]*$/;

for (const { value, address } of GITHUB_ADDRESSES) {
  const own =
    numberStartsWithZero.test(value) ||
    (address?.kind === "issue" && githubAddressURL(address) === value);
  test(`beside the link ${value}, the repo: label is ${own ? "the issue's own" : "an ordinary label"}`, async () => {
    const repoLabel = address === null ? "repo:o/r" : `repo:${address.owner}/${address.name}`;

    expect(await pickTwentyFirstLabel(repoLabel, value)).toEqual({
      refused: !own,
      selected: own ? "true" : "false",
    });
  });
}

test("a repo: label whose capital letter Dispatch lowers to the i of its link is the issue's own", async () => {
  expect(
    await pickTwentyFirstLabel(
      "repo:\u0130stanbul/widgets",
      "https://github.com/istanbul/widgets/issues/7"
    )
  ).toEqual({ refused: false, selected: "true" });
});
