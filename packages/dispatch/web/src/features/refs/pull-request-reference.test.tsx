import { beforeAll, expect, spyOn, test } from "bun:test";
import { render, waitFor, within } from "@testing-library/react";
import type { ComponentProps, ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { newQueryClient, signedInAsReader } from "../../__tests__/draft-matrix-fixture";
import { api } from "../../api/client";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  PullRequestUnit,
  pullRequestReferences,
  usePullRequestReferences,
} from "./pull-request-reference";
import { ReferenceHostIs } from "./reference-host";
import { ReferenceStyleContext } from "./reference-style";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const URL = "https://github.com/example-org/repo/pull/12";
const KEY = "example-org/repo#12";
const TITLE = "Keep the title in the record";
const body = () => new Response(JSON.stringify({ state: "closed", merged: true, title: TITLE }));

function host(children: ReactNode, client = signedInAsReader(newQueryClient())) {
  return (
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>{children}</NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
}

/** `MarkdownBody` in full references, as a Threads record draws its bodies under them
 *  (`ReferenceStyleContext`). */
function FullBody(props: ComponentProps<typeof MarkdownBody>): ReactNode {
  return (
    <ReferenceStyleContext.Provider value="full">
      <MarkdownBody {...props} />
    </ReferenceStyleContext.Provider>
  );
}

for (const style of [undefined, "full"] as const) {
  test(`MarkdownBody's ${style ?? "default"} mode ${style === "full" ? "draws" : "does not draw"} inline PR state, key and title`, async () => {
    const github = spyOn(api, "githubRest").mockImplementation(async () => body());
    const view = render(
      host(
        <ReferenceStyleContext.Provider value={style ?? "compact"}>
          <MarkdownBody markdown={`Read ${URL} and ${KEY}.`} />
        </ReferenceStyleContext.Provider>
      )
    );
    try {
      if (style === "full") {
        await waitFor(() =>
          expect(view.container.querySelectorAll('[data-status-glyph="✓"]')).toHaveLength(2)
        );
        const links = view.getAllByRole("link");
        expect(links).toHaveLength(2);
        for (const link of links) {
          expect(link.textContent?.replace(/\s+/gu, " ").trim()).toBe(`${KEY} ${TITLE}`);
          expect(link.getAttribute("href")).toBe(URL);
          const prefix = link.querySelector(".whitespace-nowrap") as HTMLElement;
          expect(prefix.textContent).toContain(KEY);
          expect(prefix.textContent).not.toContain(TITLE);
          expect(prefix.nextSibling?.textContent).toBe(TITLE);
        }
        expect(github).toHaveBeenCalledTimes(1);
        expect(github.mock.calls[0]?.[0]).toBe("repos/example-org/repo/pulls/12");
      } else {
        await waitFor(() =>
          expect(view.container.querySelector(".dispatch-markdown")?.textContent).toContain(URL)
        );
        expect(view.container.querySelector("[data-pull-request-reference]")).toBeNull();
        expect(view.container.textContent).toContain(URL);
        expect(view.container.textContent).not.toContain(TITLE);
        expect(github).not.toHaveBeenCalled();
      }
    } finally {
      view.unmount();
      github.mockRestore();
    }
  });
}

function RowUnits({ text }: { readonly text: string }): ReactNode {
  const references = usePullRequestReferences(text);
  return (
    <div data-row-units="">
      {references.map((reference) => (
        <span data-row-unit="" key={reference.start}>
          <PullRequestUnit form="row" reference={reference} />
        </span>
      ))}
    </div>
  );
}

test("the row form and a full Markdown body share one cached read per distinct PR", async () => {
  const github = spyOn(api, "githubRest").mockImplementation(async () => body());
  const view = render(
    host(
      <>
        <RowUnits text={`${URL} and ${KEY}`} />
        <FullBody markdown={`Read ${URL}.`} />
      </>
    )
  );
  try {
    await view.findByText(TITLE);
    const rows = view.container.querySelector("[data-row-units]") as HTMLElement;
    await waitFor(() => expect(rows.querySelectorAll('[data-status-glyph="✓"]')).toHaveLength(2));
    expect(rows.textContent).not.toContain(TITLE);
    for (const unit of rows.querySelectorAll("[data-row-unit]"))
      expect(unit.textContent?.trim()).toBe(KEY);
    expect(github).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    github.mockRestore();
  }
});

test("a list with no PR references sends no GitHub read", () => {
  const github = spyOn(api, "githubRest");
  const view = render(host(<RowUnits text="A comment with no pull request." />));
  try {
    expect(view.container.textContent).toBe("");
    expect(github).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    github.mockRestore();
  }
});

test("full mode leaves code and a worded link as authored", async () => {
  const github = spyOn(api, "githubRest").mockImplementation(async () => body());
  const view = render(
    host(
      <FullBody
        markdown={`Read ${URL}, not \`example-org/repo#13\` or [the change](https://github.com/example-org/repo/pull/14).`}
      />
    )
  );
  try {
    await view.findByText(TITLE);
    expect(view.container.querySelector("code")?.textContent).toBe("example-org/repo#13");
    expect(view.getByRole("link", { name: "the change" }).getAttribute("href")).toContain(
      "/pull/14"
    );
    expect(github.mock.calls.map(([path]) => path)).toEqual(["repos/example-org/repo/pulls/12"]);
  } finally {
    view.unmount();
    github.mockRestore();
  }
});

test("a control's full PR unit is inert text, not a nested link", async () => {
  const github = spyOn(api, "githubRest").mockImplementation(async () => body());
  const view = render(
    host(
      <ReferenceHostIs host="control">
        <FullBody markdown={`Read ${URL}.`} />
      </ReferenceHostIs>
    )
  );
  try {
    await view.findByText(TITLE);
    expect(view.queryByRole("link")).toBeNull();
    expect(view.container.querySelector('[data-status-glyph="✓"]')).not.toBeNull();
  } finally {
    view.unmount();
    github.mockRestore();
  }
});

test("a preserving paint retains a PR portal while surrounding text changes", async () => {
  const github = spyOn(api, "githubRest").mockImplementation(async () => body());
  const client = signedInAsReader(newQueryClient());
  const drawn = (text: string) => host(<FullBody markdown={text} preservePaintedNodes />, client);
  const view = render(drawn(`Read ${URL}.`));
  try {
    await view.findByText(TITLE);
    const link = view.container.querySelector("[data-pull-request-reference]");
    view.rerender(drawn(`Read ${URL}, then the next paragraph.`));
    await view.findByText(/then the next paragraph/);
    expect(view.container.querySelector("[data-pull-request-reference]")).toBe(link);
    expect(within(link as HTMLElement).getByText(TITLE)).toBeTruthy();
    expect(github).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    github.mockRestore();
  }
});

test("the shared parser gives a URL and repository key the same request address", () => {
  const references = pullRequestReferences(`${URL} ${KEY}`);
  expect(references.map(({ href, key, path }) => ({ href, key, path }))).toEqual([
    { href: URL, key: KEY, path: "repos/example-org/repo/pulls/12" },
    { href: URL, key: KEY, path: "repos/example-org/repo/pulls/12" },
  ]);
});

// The forms the issue card's own reader reads a pull request in (`Unfurl.tsx`'s
// `referenceWords`: `referenceSpans` and `parseGitHubAddress`), each the one pull request under
// one address and cache entry; the span is the written address, the full stop after it outside.
test("a pull request written as http://, with its host in another case, a port, a sign-in or a closing slash is the same pull request", () => {
  for (const written of [
    "http://github.com/example-org/repo/pull/12",
    "https://GitHub.com/example-org/repo/pull/12",
    "http://GITHUB.COM/example-org/repo/pull/12",
    "https://github.com:443/example-org/repo/pull/12",
    "https://user@github.com/example-org/repo/pull/12",
    `${URL}/`,
  ]) {
    const text = `Read ${written}.`;
    expect(
      pullRequestReferences(text).map(({ end, href, key, path, start }) => ({
        href,
        key,
        path,
        written: text.slice(start, end),
      })),
      written
    ).toEqual([{ href: URL, key: KEY, path: "repos/example-org/repo/pulls/12", written }]);
  }
});

test("an address the issue card reads as no pull request names none, and no part of an address is a key", () => {
  for (const text of [
    `${URL}/files`,
    "https://github.com/example-org/repo/pull/12#github.com/example-org/repo/issues/8",
    "https://github.com/example-org/repo/pull/12?x=#13",
    "https://github.com/example-org/repo/issues/12",
    "https://example.com/example-org/repo#12",
    "HTTPS://github.com/example-org/repo/pull/12",
  ]) {
    expect(pullRequestReferences(text), text).toEqual([]);
  }
  // A key beside an address still counts, in the order the text holds them.
  const text = `${KEY} then http://github.com/other/repo/pull/3`;
  expect(pullRequestReferences(text).map(({ key }) => key)).toEqual([KEY, "other/repo#3"]);
});

test("full mode draws a pull request the body wrote as http:// with its host in another case as its unit, linked as written", async () => {
  const written = "http://GitHub.com/example-org/repo/pull/12";
  const github = spyOn(api, "githubRest").mockImplementation(async () => body());
  const view = render(host(<FullBody markdown={`Read ${written} today.`} />));
  try {
    await waitFor(() =>
      expect(view.container.querySelector('[data-status-glyph="✓"]')).not.toBeNull()
    );
    const link = view.getByRole("link");
    expect(link.textContent?.replace(/\s+/gu, " ").trim()).toBe(`${KEY} ${TITLE}`);
    expect(github.mock.calls.map(([path]) => path)).toEqual(["repos/example-org/repo/pulls/12"]);
  } finally {
    view.unmount();
    github.mockRestore();
  }
});

test("a bare PR's full inline unit and its existing unfurl card make one shared request", async () => {
  const github = spyOn(api, "githubRest").mockImplementation(async () => body());
  const view = render(host(<FullBody markdown={URL} />));
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector('[data-pull-request-reference] [data-status-glyph="✓"]')
      ).not.toBeNull()
    );
    await waitFor(() => expect(view.getAllByText(TITLE)).toHaveLength(2));
    expect(github.mock.calls.map(([path]) => path)).toEqual(["repos/example-org/repo/pulls/12"]);
  } finally {
    view.unmount();
    github.mockRestore();
  }
});
