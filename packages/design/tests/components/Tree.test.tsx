import { expect, mock, test } from "bun:test";
import { Tree } from "@legion/design/components/Tree";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const items = [
  {
    value: "parent",
    label: "Parent",
    children: [
      { value: "child", label: "Child" },
      { value: "branch", label: "Branch", children: [{ value: "leaf", label: "Leaf" }] },
    ],
  },
  { value: "last", label: "Last" },
];

function expectOneTabStop(name: string) {
  const stops = screen.getAllByRole("treeitem").filter((item) => item.tabIndex === 0);
  expect(stops).toHaveLength(1);
  expect(stops[0]).toHaveAccessibleName(name);
  for (const item of screen.getAllByRole("treeitem")) {
    if (item !== stops[0]) expect(item.tabIndex).toBe(-1);
  }
}

test("Tree has one Tab stop and says its levels, selection and expansion state", async () => {
  const user = userEvent.setup();
  const view = render(
    <Tree
      items={items}
      defaultValue="child"
      defaultExpandedValues={["parent"]}
      aria-label="Files"
    />
  );
  try {
    expect(screen.getByRole("tree", { name: "Files" })).toBeInTheDocument();
    expectOneTabStop("Child");
    const parent = screen.getByRole("treeitem", { name: "Parent" });
    const child = screen.getByRole("treeitem", { name: "Child" });
    expect(parent).toHaveAttribute("aria-level", "1");
    expect(parent).toHaveAttribute("aria-expanded", "true");
    expect(child).toHaveAttribute("aria-level", "2");
    expect(child).toHaveAttribute("aria-selected", "true");
    expect(child).not.toHaveAttribute("aria-expanded");
    await user.tab();
    expect(child).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test.each([
  { key: "ArrowDown", selected: "child", expected: "Branch" },
  { key: "ArrowUp", selected: "child", expected: "Parent" },
  { key: "Home", selected: "child", expected: "Parent" },
  { key: "End", selected: "child", expected: "Last" },
])("Tree $key moves between visible rows to $expected", async ({ key, selected, expected }) => {
  const user = userEvent.setup();
  const view = render(
    <Tree
      items={items}
      defaultValue={selected}
      defaultExpandedValues={["parent"]}
      aria-label="Files"
    />
  );
  try {
    await user.tab();
    await user.keyboard(`{${key}}`);
    expect(screen.getByRole("treeitem", { name: expected })).toHaveFocus();
    expectOneTabStop(expected);
    expect(screen.queryByRole("treeitem", { name: "Leaf" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("Tree ArrowRight expands a collapsed node without moving focus", async () => {
  const user = userEvent.setup();
  const view = render(<Tree items={items} aria-label="Files" />);
  try {
    await user.tab();
    const parent = screen.getByRole("treeitem", { name: "Parent" });
    expect(parent).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("treeitem", { name: "Child" })).not.toBeInTheDocument();
    await user.keyboard("{ArrowRight}");
    expect(parent).toHaveAttribute("aria-expanded", "true");
    expect(parent).toHaveFocus();
    expect(screen.getByRole("treeitem", { name: "Child" })).toBeInTheDocument();
    expectOneTabStop("Parent");
  } finally {
    view.unmount();
  }
});

test("Tree ArrowRight enters the first child of an expanded node", async () => {
  const user = userEvent.setup();
  const view = render(<Tree items={items} defaultExpandedValues={["parent"]} aria-label="Files" />);
  try {
    await user.tab();
    await user.keyboard("{ArrowRight}");
    expect(screen.getByRole("treeitem", { name: "Child" })).toHaveFocus();
    expectOneTabStop("Child");
  } finally {
    view.unmount();
  }
});

test("Tree ArrowLeft collapses an expanded node without moving focus", async () => {
  const user = userEvent.setup();
  const view = render(<Tree items={items} defaultExpandedValues={["parent"]} aria-label="Files" />);
  try {
    await user.tab();
    await user.keyboard("{ArrowLeft}");
    const parent = screen.getByRole("treeitem", { name: "Parent" });
    expect(parent).toHaveAttribute("aria-expanded", "false");
    expect(parent).toHaveFocus();
    expect(screen.queryByRole("treeitem", { name: "Child" })).not.toBeInTheDocument();
    expectOneTabStop("Parent");
  } finally {
    view.unmount();
  }
});

test.each([
  { selected: "child", name: "Child" },
  { selected: "branch", name: "Branch" },
])(
  "Tree ArrowLeft moves from a leaf or collapsed node ($name) to its parent",
  async ({ selected, name }) => {
    const user = userEvent.setup();
    const view = render(
      <Tree
        items={items}
        defaultValue={selected}
        defaultExpandedValues={["parent"]}
        aria-label="Files"
      />
    );
    try {
      await user.tab();
      expect(screen.getByRole("treeitem", { name })).toHaveFocus();
      await user.keyboard("{ArrowLeft}");
      expect(screen.getByRole("treeitem", { name: "Parent" })).toHaveFocus();
      expectOneTabStop("Parent");
      expect(screen.getByRole("treeitem", { name: "Parent" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
    } finally {
      view.unmount();
    }
  }
);

test("Tree Enter selects the active row without changing expansion", async () => {
  const user = userEvent.setup();
  const change = mock();
  const view = render(<Tree items={items} onValueChange={change} aria-label="Files" />);
  try {
    await user.tab();
    await user.keyboard("{ArrowDown}{Enter}");
    expect(screen.getByRole("treeitem", { name: "Last" })).toHaveAttribute("aria-selected", "true");
    expect(change).toHaveBeenCalledWith("last");
    expect(screen.getByRole("treeitem", { name: "Parent" })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
  } finally {
    view.unmount();
  }
});

test("a controlled collapse keeps one Tab stop on the closest visible ancestor", async () => {
  const user = userEvent.setup();
  const view = render(
    <Tree
      items={items}
      defaultValue="leaf"
      expandedValues={["parent", "branch"]}
      aria-label="Files"
    />
  );
  try {
    await user.tab();
    expect(screen.getByRole("treeitem", { name: "Leaf" })).toHaveFocus();
    view.rerender(
      <Tree items={items} defaultValue="leaf" expandedValues={["branch"]} aria-label="Files" />
    );
    expect(screen.queryByRole("treeitem", { name: "Leaf" })).not.toBeInTheDocument();
    expectOneTabStop("Parent");
  } finally {
    view.unmount();
  }
});
