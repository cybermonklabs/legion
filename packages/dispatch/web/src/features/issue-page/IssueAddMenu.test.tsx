/**
 * What Add reaches: a control named for an entry, under the panel (or the `aside` that holds it)
 * or under the issue's header, and no other element of the page that has the same name. Add reads
 * the page after each commit of its own and on each change under those two, and on a page of
 * thousands of elements a search of the whole document made each read walk them all.
 */

import { afterEach, expect, mock, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { details } from "../../__tests__/issue-picks";
import { assigneeControlName } from "../issue/AssigneeControl";
import { labelsControlName } from "../issue/IssueLabels";
import { IssueAddMenu } from "./IssueAddMenu";
import { PROPERTY_LABELS } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

afterEach(() => {
  cleanup();
});

/** The name of the control that sets the labels of an issue that has none. */
const LABELS_CONTROL = labelsControlName(details.key, {
  labels: [],
  saving: false,
  words: { ANSWER_LINES, CONTROL_LABELS },
});

/** The name of the control that sets the assignee. */
const ASSIGNEE_CONTROL = assigneeControlName(details.key);

/** A press on a control `named` that the test can count. */
function Control({ named, onPress }: { named: string; onPress?: () => void }): ReactNode {
  return (
    <button aria-label={named} onClick={onPress} type="button">
      {named}
    </button>
  );
}

/**
 * Add on a page of its own: `header` stands in the issue's header, `panel` in the panel Add is
 * drawn in, and `elsewhere` in the rest of the page, which Add does not search. `before` stands
 * ahead of all three, as the rows of a conversation stand ahead of the panel in the page's
 * order. The issue has no assignee and no label, so Add lists Assignee and Labels exactly while
 * the page draws the control each is set by.
 */
function Page({
  before,
  elsewhere,
  header,
  panel,
}: {
  before?: ReactNode;
  elsewhere?: ReactNode;
  header?: ReactNode;
  panel?: ReactNode;
}): ReactNode {
  const panelBox = useRef<HTMLElement>(null);
  return (
    <>
      {before}
      <div data-issue-header="">{header}</div>
      <section ref={panelBox}>
        <IssueAddMenu
          drawerBox={null}
          isClosed={false}
          issue={{ ...details, assignee: null, labels: [] }}
          onOpenField={() => {}}
          panel={panelBox}
        />
        {panel}
      </section>
      <div>{elsewhere}</div>
    </>
  );
}

/** Opens Add's menu and hands back what it lists. */
async function entriesListed(): Promise<string[]> {
  await userEvent.setup().click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
  return screen.getAllByRole("menuitem").map((entry) => entry.textContent ?? "");
}

// Parent and Route need no control, so they are listed whatever the page draws.
test("Add lists no entry for a control drawn outside the panel and the header", async () => {
  render(
    <Page
      elsewhere={<Control named={LABELS_CONTROL} />}
      before={<Control named={ASSIGNEE_CONTROL} />}
    />
  );

  expect(await entriesListed()).toEqual([PROPERTY_LABELS.parent, PROPERTY_LABELS.route]);
});

test("Add lists the entry of a control under the panel and of one under the header", async () => {
  render(
    <Page
      header={<Control named={ASSIGNEE_CONTROL} />}
      panel={<Control named={LABELS_CONTROL} />}
    />
  );

  expect(await entriesListed()).toEqual([
    PROPERTY_LABELS.parent,
    PROPERTY_LABELS.assignee,
    PROPERTY_LABELS.labels,
    PROPERTY_LABELS.route,
  ]);
});

// The same name drawn twice, the first of them where Add does not look and refusing a press: the
// one under the panel is the control Add reaches, and a press on its entry opens it.
test("a press on an entry opens the control under the panel, not one of the same name before it", async () => {
  const outside = mock(() => {});
  const inside = mock(() => {});
  render(
    <Page
      before={
        <button aria-disabled="true" aria-label={LABELS_CONTROL} onClick={outside} type="button">
          Labels
        </button>
      }
      panel={<Control named={LABELS_CONTROL} onPress={inside} />}
    />
  );

  expect(await entriesListed()).toContain(PROPERTY_LABELS.labels);
  await userEvent.setup().click(screen.getByRole("menuitem", { name: PROPERTY_LABELS.labels }));

  expect(inside, "the press did not open the control under the panel").toHaveBeenCalledTimes(1);
  expect(outside, "the press opened a control outside the panel").not.toHaveBeenCalled();
});
