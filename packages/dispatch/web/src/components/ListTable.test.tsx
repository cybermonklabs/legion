import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { openList, optionNames } from "../__tests__/list-picks";
import { appKeymap, useKeymapScope } from "../hooks/keymap";
import { KeymapProvider } from "./KeymapProvider";
import { FactCell, ListTable, type ListTableRead, listTable, NameCell } from "./ListTable";

interface Deploy {
  readonly id: string;
  readonly region: string;
  readonly service: string;
}

const DEPLOYS = listTable<Deploy>({
  acts: 120,
  address: { sorting: [{ desc: false, id: "service" }] },
  columns: [
    {
      by: (deploy) => deploy.service,
      cell: ({ row: { original: deploy } }) => (
        <NameCell
          facts={[deploy.region, <time key="made">today</time>]}
          name={deploy.service}
          to={`/deploys/${deploy.id}`}
        />
      ),
      header: "Service",
      id: "service",
      min: 120,
      pinned: true,
      size: 240,
      text: (deploy) => deploy.service,
    },
    {
      cell: ({ row }) => <FactCell>{row.original.region}</FactCell>,
      group: (deploy) => deploy.region,
      header: "Region",
      id: "region",
      min: 80,
      size: 120,
      values: (deploy) => [deploy.region],
    },
  ],
  fills: "service",
  getRowId: (deploy) => deploy.id,
  id: "deploys",
  many: "deploys",
  matches: (deploy, search) => deploy.service.includes(search.trim().toLowerCase()),
  one: "deploy",
});

const ROWS: readonly Deploy[] = Array.from({ length: 62 }, (_, at) => ({
  id: `d${at}`,
  region: at % 2 === 0 ? "eu" : "us",
  service: `service-${String(at + 1).padStart(2, "0")}`,
}));

const READ: ListTableRead = {
  error: null,
  errorUpdateCount: 0,
  isError: false,
  refetch: () => Promise.resolve(),
};
const FAILED: ListTableRead = {
  ...READ,
  error: new Error("no"),
  errorUpdateCount: 1,
  isError: true,
};

function Scope(): ReactNode {
  useKeymapScope("project");
  return <output>{useLocation().search}</output>;
}

function Deploys(props: Partial<Parameters<typeof ListTable<Deploy>>[0]>): ReactNode {
  return (
    <ListTable
      acts={(deploy) =>
        deploy.id === "d1"
          ? []
          : [{ label: "Stop", name: `Stop ${deploy.service}`, onPress: () => undefined }]
      }
      empty="No deploys match."
      kind={DEPLOYS}
      label="Deploys"
      read={READ}
      rowLabel={(deploy) => deploy.service}
      rows={ROWS}
      {...props}
    />
  );
}

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
  localStorage.clear();
});

function draw(children: ReactNode, { search = "", width = 1000 } = {}) {
  const sizes = (["clientHeight", "offsetHeight"] as const).map((name) => {
    const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get() {
        return this.dataset.testid?.endsWith("-table-scroll") ? 6000 : 40;
      },
    });
    return () => {
      if (own) Object.defineProperty(HTMLElement.prototype, name, own);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    };
  });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = this.getAttribute("data-testid")?.endsWith("-table-scroll") === true;
    return new DOMRect(0, 0, box ? width : 100, 40);
  });
  const view = render(
    <MemoryRouter initialEntries={[`/deploys${search}`]}>
      <KeymapProvider>
        <Scope />
        {children}
      </KeymapProvider>
    </MemoryRouter>
  );
  restores.push(() => {
    view.unmount();
    rect.mockRestore();
    for (const restore of sizes) restore();
  });
  return view;
}

const rowsIn = () => screen.getByRole("table").querySelectorAll("[data-deploy-row]").length;
const pager = () => screen.getByTestId("deploys-table-pager");

test("a list draws fifty rows a page with its numbers, and offers no page that holds every row", async () => {
  const user = userEvent.setup();
  draw(<Deploys />);
  await waitFor(() => expect(rowsIn()).toBe(50));
  expect(pager()).toHaveTextContent("62 of 62 deploys");
  expect(pager()).toHaveTextContent("Rows 1–50 of 62");
  expect(pager()).toHaveTextContent("Page 1 of 2");
  const sizes = await openList(user, "Rows per page");
  expect(optionNames(sizes)).toEqual([
    "25 per page",
    "50 per page",
    "100 per page",
    "250 per page",
  ]);
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: "Next ›" }));
  await waitFor(() => expect(rowsIn()).toBe(12));
  expect(pager()).toHaveTextContent("Rows 51–62 of 62");
});

test("one page of rows keeps the search field and the numbers", async () => {
  draw(<Deploys rows={ROWS.slice(0, 3)} />);
  await waitFor(() => expect(rowsIn()).toBe(3));
  expect(screen.getByRole("searchbox", { name: "Search deploys" })).toBeVisible();
  expect(pager()).toHaveTextContent("Rows 1–3 of 3");
  expect(pager()).toHaveTextContent("Page 1 of 1");
});

test("a page that the list does not reach any more becomes its last page", async () => {
  draw(<Deploys />, { search: "?page=9" });
  await waitFor(() => expect(pager()).toHaveTextContent("Page 2 of 2"));
  expect(screen.getByRole("status")).toHaveTextContent("?page=2");
});

test("while the rows are out the toolbar, the head and the pager stand, and nothing counts them", () => {
  draw(<Deploys rows={undefined} />, { search: "?page=2" });
  expect(screen.getByRole("searchbox", { name: "Search deploys" })).toBeVisible();
  expect(screen.getByRole("columnheader", { name: /Service/ })).toBeVisible();
  expect(screen.getByText("Loading deploys…")).toBeVisible();
  expect(pager()).not.toHaveTextContent("of 0");
  expect(pager()).toHaveTextContent("Page 2");
  expect(screen.queryByText("No deploys match.")).toBeNull();
});

test("a failed read says so in the place of the rows, and its Retry brings them and keeps the reader at the list", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  function Page(): ReactNode {
    const [rows, setRows] = useState<readonly Deploy[]>();
    const [read, setRead] = useState(FAILED);
    const refetch = async () => {
      setRead({ ...READ, errorUpdateCount: FAILED.errorUpdateCount });
      await answer.promise;
      setRows(ROWS);
    };
    return <Deploys read={{ ...read, refetch }} rows={rows} />;
  }
  draw(<Page />);
  const box = screen.getByTestId("deploys-table-scroll");
  const line = within(box).getByText("Could not load deploys.");
  expect(pager()).not.toHaveTextContent("of 0");
  await user.click(screen.getByRole("button", { name: "Retry loading deploys" }));
  expect(line).toBeVisible();
  answer.resolve();
  await waitFor(() => expect(rowsIn()).toBe(50));
  expect(screen.queryByText("Could not load deploys.")).toBeNull();
  expect(box).toHaveFocus();
});

test("a failed refresh keeps the rows and says so above them", async () => {
  const refetch = mock(() => Promise.resolve());
  const user = userEvent.setup();
  draw(<Deploys read={{ ...FAILED, refetch }} />);
  await waitFor(() => expect(rowsIn()).toBe(50));
  const line = screen.getByText("Could not refresh deploys.");
  expect(screen.getByTestId("deploys-table-scroll")).not.toContainElement(line);
  await user.click(screen.getByRole("button", { name: "Retry loading deploys" }));
  expect(refetch).toHaveBeenCalledTimes(1);
});

test("f goes to the search field, and a word there leaves the rows that hold it", async () => {
  const user = userEvent.setup();
  draw(<Deploys />);
  await user.keyboard("f");
  expect(screen.getByRole("searchbox", { name: "Search deploys" })).toHaveFocus();
  await user.keyboard("service-4");
  await waitFor(() => expect(rowsIn()).toBe(10));
  expect(pager()).toHaveTextContent("10 of 62 deploys");
  await user.keyboard("x");
  expect(await screen.findByText("No deploys match.")).toBeVisible();
});

test("of two lists on a page, f and the row keys go to the one that takes the page's keys", async () => {
  const user = userEvent.setup();
  const hosts = listTable<Deploy>({
    address: {
      pageSize: 5,
      pageSizes: [5, 25, 50],
      prefix: "hosts",
      sorting: [{ desc: false, id: "host" }],
    },
    columns: [
      {
        by: (host) => host.service,
        cell: ({ row: { original: host } }) => (
          <NameCell facts={[]} name={host.service} to={`/hosts/${host.id}`} />
        ),
        header: "Host",
        id: "host",
        min: 120,
        size: 240,
        text: (host) => host.service,
      },
    ],
    fills: "host",
    getRowId: (host) => host.id,
    id: "hosts",
    many: "hosts",
    matches: () => true,
    one: "host",
    pageKeys: false,
  });
  draw(
    <>
      <ListTable
        empty="No hosts match."
        kind={hosts}
        label="Hosts"
        read={READ}
        rowLabel={(host) => `host ${host.service}`}
        rows={ROWS}
      />
      <Deploys rows={ROWS.slice(0, 3)} />
    </>
  );
  expect(screen.getByTestId("hosts-table-pager")).toHaveTextContent("Page 1 of 13");
  const searchHosts = screen.getByRole("searchbox", { name: "Search hosts" });
  expect(searchHosts).not.toHaveAttribute("aria-keyshortcuts");
  await user.keyboard("j");
  expect(await screen.findByRole("row", { name: "service-01" })).toHaveFocus();
  const host = screen.getByRole("row", { name: "host service-01" });
  host.focus();
  await user.keyboard("j");
  expect(screen.getByRole("row", { name: "host service-02" })).toHaveFocus();
  expect(appKeymap.conflicts()).toEqual([]);
  await user.keyboard("f");
  expect(screen.getByRole("searchbox", { name: "Search deploys" })).toHaveFocus();
});

test("a wide list gives each fact a column and the acts a cell of their own", async () => {
  draw(<Deploys />);
  const row = await screen.findByRole("row", { name: "service-01" });
  expect(
    within(row)
      .getAllByRole("cell")
      .map((cell) => cell.textContent)
  ).toEqual(["service-01", "eu", "Stop"]);
  expect(within(row).getByRole("link", { name: "service-01" })).toHaveAttribute(
    "href",
    "/deploys/d0"
  );
  const without = screen.getByRole("row", { name: "service-02" });
  expect(within(without).getAllByRole("cell")).toHaveLength(3);
  expect(within(without).queryByRole("button")).toBeNull();
});

test("a column that leaves width to the one that fills gives up its own first", async () => {
  const wide = listTable<Deploy>({
    acts: 120,
    address: { sorting: [{ desc: false, id: "service" }] },
    columns: [
      {
        by: (deploy) => deploy.service,
        cell: ({ row }) => <NameCell facts={[]} name={row.original.service} />,
        header: "Service",
        id: "service",
        min: 120,
        size: 240,
      },
      {
        cell: ({ row }) => <FactCell>{row.original.region}</FactCell>,
        header: "Region",
        id: "region",
        leaves: 180,
        min: 140,
        size: 400,
      },
    ],
    fills: "service",
    getRowId: (deploy) => deploy.id,
    id: "deploys",
    many: "deploys",
    matches: () => true,
    one: "deploy",
  });
  draw(<Deploys kind={wide} />, { width: 660 });
  expect(await screen.findByRole("columnheader", { name: /^Region/ })).toHaveStyle({
    width: "360px",
  });
  expect(screen.getByRole("columnheader", { name: /^Service/ })).toHaveStyle({ width: "180px" });
});

test("a list without acts gives their width to the column that fills", async () => {
  const { rerender } = draw(<Deploys />, { width: 660 });
  const service = await screen.findByRole("columnheader", { name: /^Service/ });
  expect(service).toHaveStyle({ width: "420px" });
  rerender(
    <MemoryRouter>
      <KeymapProvider>
        <Scope />
        <Deploys acts={undefined} />
      </KeymapProvider>
    </MemoryRouter>
  );
  expect(screen.getByRole("columnheader", { name: /^Service/ })).toHaveStyle({ width: "540px" });
});

test("a list that scrolls with its page sets no height to its box", async () => {
  const { unmount } = draw(<Deploys />);
  expect((await screen.findByTestId("deploys-table-scroll")).style.maxHeight).not.toBe("");
  unmount();
  draw(<Deploys kind={{ ...DEPLOYS, pageScrolls: true }} />);
  const box = await screen.findByTestId("deploys-table-scroll");
  expect(box.style.maxHeight).toBe("");
  expect(box.style.height).toBe("");
});

test("on a phone the other facts stand under the name and the acts beside it", async () => {
  draw(<Deploys />, { width: 340 });
  const row = await screen.findByRole("row", { name: "service-01" });
  expect(within(row).getAllByRole("cell")).toHaveLength(1);
  expect(row).toHaveTextContent("service-01eu · todayStop");
  expect(within(row).getByRole("link", { name: "service-01" })).toHaveTextContent(
    "service-01eu · today"
  );
});

test("on a phone the other facts of a name that is no link stand under the name and the acts", async () => {
  const user = userEvent.setup();
  const pressed: [string, string | null][] = [];
  const plain = listTable<Deploy>({
    acts: 120,
    address: { sorting: [{ desc: false, id: "service" }] },
    columns: [
      {
        by: (deploy) => deploy.service,
        cell: ({ row }) => (
          <NameCell facts={[row.original.region, "today"]} name={row.original.service} />
        ),
        header: "Service",
        id: "service",
        min: 120,
        pinned: true,
        size: 240,
      },
      {
        cell: ({ row }) => <FactCell>{row.original.region}</FactCell>,
        header: "Region",
        id: "region",
        min: 120,
        size: 120,
      },
    ],
    fills: "service",
    getRowId: (deploy) => deploy.id,
    id: "deploys",
    many: "deploys",
    matches: () => true,
    one: "deploy",
  });
  draw(
    <Deploys
      acts={({ id, service }) => [
        {
          attributes: { "data-stop": id },
          label: "Stop",
          name: `Stop ${service}`,
          onPress: (opener) => pressed.push([id, opener.getAttribute("data-stop")]),
          pending: id === "d1",
        },
      ]}
      kind={plain}
    />,
    { width: 340 }
  );
  const row = await screen.findByRole("row", { name: "service-01" });
  expect(row).toHaveTextContent("service-01Stopeu · today");
  await user.click(within(row).getByRole("button", { name: "Stop service-01" }));
  const held = screen.getByRole("button", { name: "Stop service-02" });
  expect(held).toHaveAttribute("aria-busy", "true");
  await user.click(held);
  expect(pressed).toEqual([["d0", "d0"]]);
});

test("View groups the rows, and a group names how many of its rows stand on this page", async () => {
  const user = userEvent.setup();
  draw(<Deploys />);
  await user.click(screen.getByRole("button", { name: "View" }));
  await user.click(await screen.findByRole("radio", { name: "Region" }));
  expect(await screen.findByRole("button", { name: "Collapse eu, 31 deploys" })).toBeVisible();
  expect(screen.getByRole("button", { name: /^Collapse us, \d+ of 31 deploys$/ })).toBeVisible();
});
