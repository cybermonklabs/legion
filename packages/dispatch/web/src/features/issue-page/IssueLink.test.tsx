import { expect, test } from "bun:test";
import { act } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef } from "react";
import { Route, Routes } from "react-router-dom";

import { IssueLink } from "./IssueLink";
import { presetPath } from "./issue-address";
import { drawReaderNavigation } from "./reader-entry-fixture";
import { recordedRowOf } from "./readers-row-record";

const DECISIONS = presetPath("CORE-1", "decisions");
const SPEC = `${presetPath("CORE-1", "spec")}?q=reader#b-r2`;

for (const protocolRelative of [false, true]) {
  test.each([
    { basename: "/", urlBase: "" },
    { basename: "/dispatch", urlBase: "/dispatch" },
    { basename: "/dispatch/", urlBase: "/DISPATCH" },
  ])(
    `a same-origin ${protocolRelative ? "protocol-relative" : "absolute"} link follows its URL and records the outgoing row under basename %j`,
    async ({ basename, urlBase }) => {
      const ref = createRef<HTMLAnchorElement>();
      const origin = protocolRelative ? `//${window.location.host}` : window.location.origin;
      const to = `${origin}${urlBase}${SPEC}`;
      let clicked = false;
      const view = drawReaderNavigation(
        <IssueLink
          onClick={(event) => {
            clicked = !event.defaultPrevented;
          }}
          preventScrollReset
          ref={ref}
          state={{ destination: true }}
          to={to}
          viewTransition
        >
          Read Spec
        </IssueLink>,
        "decisions",
        { basename }
      );
      try {
        const link = view.getByRole("link", { name: "Read Spec" });
        if (!(link instanceof HTMLAnchorElement))
          throw new Error("Read Spec is drawn as no anchor");
        expect(ref.current).toBe(link);
        expect(link).toHaveAttribute("href", to);
        await userEvent.click(link);
        expect(clicked).toBe(true);
        expect(view.held.address).toBe(SPEC);
        expect(view.held.state).toEqual({ destination: true });
        await act(async () => {
          await view.held.navigate?.(-1);
        });
        expect(view.held.address).toBe(DECISIONS);
        expect(view.held.state).toMatchObject({ kept: true });
        expect(recordedRowOf(view.held.state)).toMatchObject({
          readerPlace: { at: 0, drawings: [{ id: "reader-row" }], top: 332 },
          readerRow: "reader-row",
          readerTop: false,
        });
      } finally {
        view.restore();
      }
    }
  );
}

test.each([
  { relative: undefined, to: "..", expected: "/" },
  { relative: "route", to: "..", expected: "/" },
  { relative: "path", to: "..", expected: "/issues/CORE-1" },
  {
    relative: "path",
    to: { pathname: "../spec", search: "?q=reader", hash: "#b-r2" },
    expected: SPEC,
  },
] as const)("a relative link keeps route/path resolution and the basename: %j", async (link) => {
  const view = drawReaderNavigation(
    <Routes>
      <Route
        element={
          <IssueLink relative={link.relative} to={link.to}>
            Read elsewhere
          </IssueLink>
        }
        path="/issues/:key/decisions"
      />
      <Route element={null} path="*" />
    </Routes>,
    "decisions",
    { basename: "/dispatch" }
  );
  try {
    await userEvent.click(view.getByRole("link", { name: "Read elsewhere" }));
    expect(view.held.address).toBe(link.expected);
    await act(async () => {
      await view.held.navigate?.(-1);
    });
    expect(view.held.address).toBe(DECISIONS);
    expect(recordedRowOf(view.held.state)?.readerPlace?.top).toBe(332);
  } finally {
    view.restore();
  }
});

test.each([
  { name: "another origin", path: "/dispatch/spec", otherOrigin: true, props: {} },
  { name: "outside the basename", path: "/outside/spec", props: {} },
  { name: "a basename prefix without a path boundary", path: "/dispatcher/spec", props: {} },
  { name: "another tab", path: "/dispatch/spec", props: { target: "_blank" } },
  { name: "a download", path: "/dispatch/spec", props: { download: true } },
  { name: "an empty download attribute", path: "/dispatch/spec", props: { download: "" } },
  { name: "a named download", path: "/dispatch/spec", props: { download: "spec.md" } },
  { name: "a document reload", path: "/dispatch/spec", props: { reloadDocument: true } },
])("a link keeps its browser default and outgoing entry: %j", async (link) => {
  const origin = link.otherOrigin ? "https://elsewhere.example" : window.location.origin;
  const view = drawReaderNavigation(
    <IssueLink {...link.props} to={`${origin}${link.path}`}>
      Read elsewhere
    </IssueLink>,
    "decisions",
    { basename: "/dispatch" }
  );
  const key = view.held.key;
  let intercepted: boolean | undefined;
  // Read React's decision before preventing happy-dom's document navigation.
  const browser = (event: Event) => {
    intercepted = event.defaultPrevented;
    event.preventDefault();
  };
  document.addEventListener("click", browser);
  try {
    await userEvent.click(view.getByRole("link", { name: "Read elsewhere" }));
    expect(intercepted).toBe(false);
    expect(view.held.key).toBe(key);
    expect(view.held.address).toBe(DECISIONS);
    expect(view.held.state).toEqual({ kept: true });
  } finally {
    document.removeEventListener("click", browser);
    view.restore();
  }
});

test.each([undefined, true, false])(
  "a same-address absolute link keeps the explicit replace choice %s",
  async (replace) => {
    const view = drawReaderNavigation(
      <IssueLink
        replace={replace}
        state={{ destination: true }}
        to={`${window.location.origin}/dispatch${DECISIONS}`}
      >
        This view
      </IssueLink>,
      "decisions",
      { basename: "/dispatch" }
    );
    try {
      await userEvent.click(view.getByRole("link", { name: "This view" }));
      expect(view.held.address).toBe(DECISIONS);
      expect(view.held.state).toEqual({ destination: true });
      const destinationKey = view.held.key;
      await act(async () => {
        await view.held.navigate?.(-1);
      });
      if (replace === false) {
        expect(view.held.key).not.toBe(destinationKey);
        expect(view.held.state).toMatchObject({ kept: true });
        expect(recordedRowOf(view.held.state)?.readerPlace?.top).toBe(332);
      } else {
        expect(view.held.key).toBe(destinationKey);
        expect(view.held.state).toEqual({ destination: true });
      }
    } finally {
      view.restore();
    }
  }
);
