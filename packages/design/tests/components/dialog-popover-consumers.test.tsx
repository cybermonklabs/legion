import { expect, test } from "bun:test";
import { Dialog, DialogPopup, DialogTrigger } from "@legion/design/components/Dialog";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { PanelTrigger } from "@legion/design/components/PanelTrigger";
import { Popover, PopoverPopup, PopoverTrigger } from "@legion/design/components/Popover";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

function DialogOnAPage({ children, label }: { children: ReactNode; label: string }) {
  const field = useRef<HTMLInputElement>(null);
  return (
    <Dialog>
      <DialogTrigger>{`Open ${label}`}</DialogTrigger>
      <DialogPopup aria-label={label} initialFocus={field}>
        <input aria-label={`${label} title`} ref={field} />
        {children}
      </DialogPopup>
    </Dialog>
  );
}

function ProjectList() {
  const [open, setOpen] = useState(false);
  const [project, setProject] = useState<string>();
  return (
    <MultiSelect
      emptyMessage="No projects"
      label="Project"
      mode="single"
      onOpenChange={setOpen}
      onPick={setProject}
      open={open}
      options={["ACME", "LEGION"]}
      searchLabel="Search projects"
      value={project}
    />
  );
}

test("a modal leaves focus and drafts in the search box of its own portalled MultiSelect", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="New issue">
        <ProjectList />
      </DialogOnAPage>
    </KeymapProvider>
  );
  try {
    const opener = screen.getByRole("button", { name: "Open New issue" });
    await user.click(opener);
    const dialog = screen.getByRole("dialog", { name: "New issue" });
    const title = screen.getByRole("textbox", { name: "New issue title" });
    await user.type(title, "Issue draft");
    await user.click(screen.getByRole("button", { name: "Project" }));
    const box = screen.getByRole("combobox", { name: "Search projects" });
    expect(dialog.contains(box)).toBe(false);
    expect(box).toHaveFocus();
    await user.keyboard("LEG");
    expect(box).toHaveValue("LEG");
    expect(title).toHaveValue("Issue draft");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("combobox", { name: "Search projects" })).toBeNull();
    expect(screen.getByRole("button", { name: "Project" })).toHaveFocus();
    expect(title).toHaveValue("Issue draft");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "New issue" })).toBeNull();
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function AutofocusedStatusList() {
  const [open, setOpen] = useState(true);
  return (
    <PanelTrigger label="Status" open={open} onOpenChange={setOpen}>
      {() => (
        <>
          <button type="button">Todo</button>
          {/* biome-ignore lint/a11y/noAutofocus: tests a search field that takes focus while its portal mounts. */}
          <input aria-label="Status words" autoFocus />
        </>
      )}
    </PanelTrigger>
  );
}

test("a modal opened with its own list keeps the list's autofocused field and closes it before the modal", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="Sheet">
        <AutofocusedStatusList />
      </DialogOnAPage>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Open Sheet" }));
    const sheet = screen.getByRole("dialog", { name: "Sheet" });
    const box = screen.getByRole("textbox", { name: "Status words" });
    expect(sheet.contains(box)).toBe(false);
    expect(box).toHaveFocus();
    await user.keyboard("draft");
    expect(box).toHaveValue("draft");
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Status" })).toBeNull();
    expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Sheet" })).toBe(sheet);
  } finally {
    view.unmount();
  }
});

function NestedPairWithAList() {
  const [outer, setOuter] = useState(false);
  const [inner, setInner] = useState(false);
  return (
    <>
      <button
        type="button"
        onClick={() => {
          setOuter(true);
          setInner(true);
        }}
      >
        Open the pair
      </button>
      <Dialog open={outer} onOpenChange={setOuter}>
        <DialogPopup aria-label="Outer">
          <button type="button">First control of Outer</button>
          <Dialog open={inner} onOpenChange={setInner}>
            <DialogPopup aria-label="Inner">
              <AutofocusedStatusList />
            </DialogPopup>
          </Dialog>
        </DialogPopup>
      </Dialog>
    </>
  );
}

test("a nested modal pair opened with its inner list returns focus through the list, inner and outer", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedPairWithAList />
    </KeymapProvider>
  );
  try {
    const opener = screen.getByRole("button", { name: "Open the pair" });
    await user.click(opener);
    const box = screen.getByRole("textbox", { name: "Status words" });
    expect(box).toHaveFocus();
    await user.keyboard("draft");
    expect(box).toHaveValue("draft");
    await user.keyboard("{Escape}");
    expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Inner" })).toBeNull();
    expect(screen.getByRole("button", { name: "First control of Outer" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function FilterWithStatus() {
  const [filter, setFilter] = useState(false);
  const [status, setStatus] = useState(false);
  return (
    <PanelTrigger label="Filter" open={filter} onOpenChange={setFilter}>
      {() => (
        <>
          <button type="button">Author</button>
          <PanelTrigger label="Status" open={status} onOpenChange={setStatus}>
            {() => <button type="button">Todo</button>}
          </PanelTrigger>
        </>
      )}
    </PanelTrigger>
  );
}

test("a modal keeps focus in a list opened from its own panel and each Escape closes only that owner", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="Palette">
        <FilterWithStatus />
      </DialogOnAPage>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Open Palette" }));
    const palette = screen.getByRole("dialog", { name: "Palette" });
    await user.click(screen.getByRole("button", { name: "Filter" }));
    const author = screen.getByRole("button", { name: "Author" });
    expect(author).toHaveFocus();
    expect(palette.contains(author)).toBe(false);
    await user.click(screen.getByRole("button", { name: "Status" }));
    const todo = screen.getByRole("button", { name: "Todo" });
    expect(todo).toHaveFocus();
    expect(palette.contains(todo)).toBe(false);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Status" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(screen.getByRole("button", { name: "Filter" })).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Palette" })).toBe(palette);
  } finally {
    view.unmount();
  }
});

function DetailsPopover() {
  return (
    <Popover>
      <PopoverTrigger>Details</PopoverTrigger>
      <PopoverPopup aria-label="Details">
        <button type="button">Edit details</button>
      </PopoverPopup>
    </Popover>
  );
}

test("a modal keeps focus in a trigger-owned portalled popover until that popover closes", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <DialogOnAPage label="Card">
        <DetailsPopover />
      </DialogOnAPage>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Open Card" }));
    const card = screen.getByRole("dialog", { name: "Card" });
    await user.click(screen.getByRole("button", { name: "Details" }));
    const edit = screen.getByRole("button", { name: "Edit details" });
    expect(card.contains(edit)).toBe(false);
    expect(edit).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Details" })).toBeNull();
    expect(screen.getByRole("button", { name: "Details" })).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Card" })).toBe(card);
  } finally {
    view.unmount();
  }
});
