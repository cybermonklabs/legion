import { Action, type BrowserHistory, createBrowserHistory, type History } from "@remix-run/router";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { unstable_HistoryRouter as HistoryRouter } from "react-router-dom";

import { subscribeReload } from "../../api/event-compatibility";
import { losesNothingOnLoad } from "./DeploymentResilience";

/**
 * The browser history the app's router moves through, except that once `fullLoad` says so a move
 * to another page loads it in full rather than in the old build's code: a push (a link, a
 * `navigate`) asks the browser for the address, and a step back or forward, whose address the
 * browser has already moved to, reloads it. A replace keeps the page, since the app replaces an
 * entry to write a page's own state into its address, not to move to another page.
 */
function fullLoadHistory(browser: BrowserHistory, fullLoad: () => boolean): History {
  return {
    get action() {
      return browser.action;
    },
    get location() {
      return browser.location;
    },
    createHref: (to) => browser.createHref(to),
    createURL: (to) => browser.createURL(to),
    encodeLocation: (to) => browser.encodeLocation(to),
    go: (delta) => browser.go(delta),
    // The history tells its listener of a replace and a push it made itself as well as of a step
    // back or forward (v5Compat), so only the step, whose address the browser has already moved
    // to, reloads.
    listen: (listener) =>
      browser.listen((update) => {
        if (update.action === Action.Pop && fullLoad()) {
          window.location.reload();
          return;
        }
        listener(update);
      }),
    push: (to, state) => {
      if (fullLoad()) {
        window.location.assign(browser.createURL(to).href);
        return;
      }
      browser.push(to, state);
    },
    replace: (to, state) => browser.replace(to, state),
  };
}

/**
 * The app's router over the browser's history. Once the page knows that every live Dispatch
 * process serves a newer build than its own - Dispatch's `update_available`, the build check on
 * focus, or its own build retired - the next move to another page loads that page in full, from
 * the build Dispatch serves now, where the page would lose nothing by it (`losesNothingOnLoad`);
 * a page that holds typed text or a write still out moves inside the app, as before. An event this
 * build cannot read says only that some newer build exists, which during a roll may not be the one
 * a load lands on, so it changes no move.
 */
export function DeploymentRouter({ children }: { children: ReactNode }): ReactNode {
  const newerBuild = useRef(false);
  const [history] = useState(() =>
    fullLoadHistory(
      createBrowserHistory({ v5Compat: true }),
      () => newerBuild.current && losesNothingOnLoad()
    )
  );
  useEffect(
    () =>
      subscribeReload((reason) => {
        if (reason !== "unknown-event") newerBuild.current = true;
      }),
    []
  );
  return <HistoryRouter history={history}>{children}</HistoryRouter>;
}
