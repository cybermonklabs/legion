import { expect, mock, test } from "bun:test";
import { Row } from "@legion/design/components/Row";
import {
  TREE_ITEM,
  Tree,
  TreeItem,
  type TreeNode,
  treeNavigationAction,
  TreeRoot,
} from "@legion/design/components/Tree";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type KeyboardEvent, useRef, useState } from "react";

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

/** A rich host retains its own actions and state; ordinary children use foundation movement. */
function ComposedTree({ onActivate }: { onActivate: () => void }) {
  const [active, setActive] = useState("parent");
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const elements = useRef(new Map<string, HTMLDivElement>());
  const visible: { node: TreeNode; level: number; expanded?: boolean }[] = [];
  const collect = (nodes: readonly TreeNode[], level: number) => {
    for (const node of nodes) {
      const open = node.children?.length ? expanded.has(node.value) : undefined;
      visible.push({ node, level, expanded: open });
      if (open) collect(node.children ?? [], level + 1);
    }
  };
  collect(items, 1);
  const toggle = (value: string) => {
    setExpanded((held) => {
      const next = new Set(held);
      if (next.has(value)) next.delete(value);
      else next.add(value);
      return next;
    });
  };
  const keyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const at = visible.findIndex(({ node }) => node.value === active);
    const action = treeNavigationAction(event.key, visible, at);
    if (action?.kind === "focus") {
      const next = visible[action.index]?.node.value;
      if (next !== undefined) elements.current.get(next)?.focus();
    } else if (action?.kind === "expand") {
      const next = visible[action.index]?.node.value;
      if (next !== undefined) toggle(next);
    } else if (event.key === "Enter") {
      onActivate();
    } else {
      return;
    }
    event.preventDefault();
  };
  return (
    <TreeRoot aria-label="Rich files" onKeyDown={keyDown}>
      {visible.map(({ node, level, expanded: open }) => (
        <Row
          {...TREE_ITEM}
          aria-expanded={open}
          aria-label={node.label}
          aria-level={level}
          data-node-id={node.value}
          key={node.value}
          onFocus={() => setActive(node.value)}
          ref={(element) => {
            if (element === null) elements.current.delete(node.value);
            else elements.current.set(node.value, element);
          }}
          tabIndex={active === node.value ? 0 : -1}
        >
          <strong>{node.label}</strong>
        </Row>
      ))}
    </TreeRoot>
  );
}

test("composed rich rows open, enter, return and close without losing their one Tab stop", async () => {
  const user = userEvent.setup();
  const activated = mock();
  const view = render(<ComposedTree onActivate={activated} />);
  try {
    expect(screen.getByRole("tree", { name: "Rich files" })).toBeInTheDocument();
    await user.tab();
    const parent = screen.getByRole("treeitem", { name: "Parent" });
    expect(parent).toHaveFocus();
    expect(parent).toHaveAttribute("data-node-id", "parent");
    await user.keyboard("{ArrowRight}");
    expect(parent).toHaveAttribute("aria-expanded", "true");
    expect(parent).toHaveFocus();
    expectOneTabStop("Parent");
    await user.keyboard("{ArrowRight}");
    expect(screen.getByRole("treeitem", { name: "Child" })).toHaveFocus();
    expectOneTabStop("Child");
    await user.keyboard("{ArrowLeft}");
    expect(parent).toHaveFocus();
    await user.keyboard("{ArrowLeft}");
    expect(parent).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("treeitem", { name: "Child" })).not.toBeInTheDocument();
    expectOneTabStop("Parent");
    await user.keyboard("{ArrowDown}{Enter}");
    expect(screen.getByRole("treeitem", { name: "Last" })).toHaveFocus();
    expectOneTabStop("Last");
    expect(activated).toHaveBeenCalledTimes(1);
    await user.keyboard("{End}");
    expect(screen.getByRole("treeitem", { name: "Last" })).toHaveFocus();
    await user.keyboard("{ArrowUp}{Home}");
    expect(parent).toHaveFocus();
    expectOneTabStop("Parent");
  } finally {
    view.unmount();
  }
});

test("TreeItem retains ordinary children and native focus semantics", async () => {
  const user = userEvent.setup();
  const view = render(
    <TreeRoot aria-label="One item">
      <TreeItem aria-label="Rich item" data-node-id="rich" tabIndex={0}>
        <strong>Rich item</strong>
      </TreeItem>
    </TreeRoot>
  );
  try {
    const item = screen.getByRole("treeitem", { name: "Rich item" });
    await user.tab();
    expect(item).toHaveFocus();
    expect(item).toHaveAttribute("data-node-id", "rich");
    expect(item.querySelector("strong")).toHaveTextContent("Rich item");
  } finally {
    view.unmount();
  }
});
