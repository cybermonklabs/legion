import {
  Button,
  Dialog,
  DialogClose,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  Field,
  Input,
} from "@legion/design/ui";
import { useEffect, useState } from "react";

export const title = "Dialog keys";

function PageKeys() {
  const [keys, setKeys] = useState<string[]>([]);
  useEffect(() => {
    const read = (event: KeyboardEvent) => {
      if (/^.$/su.test(event.key)) setKeys((before) => [...before, event.key]);
    };
    window.addEventListener("keydown", read);
    return () => window.removeEventListener("keydown", read);
  }, []);
  return (
    <p>
      Keys the page read: <output data-testid="page-keys">{keys.join(" ")}</output>
    </p>
  );
}

export function Page() {
  const [notice, setNotice] = useState("A write was refused.");
  return (
    <div className="flex max-w-md flex-col items-start gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <PageKeys />
      <Button>Page button</Button>
      <Dialog>
        <DialogTrigger>Open dialog</DialogTrigger>
        <DialogPopup aria-label="Rename">
          <DialogTitle>Rename</DialogTitle>
          <Field label="Name">
            <Input />
          </Field>
          <DialogClose>Close</DialogClose>
        </DialogPopup>
      </Dialog>
      <div
        aria-live="off"
        className="fixed top-4 right-4 z-(--layer-popup-in-modal) flex items-center gap-2 rounded-full border border-border bg-surface px-2 py-1 shadow-lg"
        data-testid="bar"
        role="toolbar"
      >
        <Button onClick={() => setNotice("The words were quoted.")}>Quote reply</Button>
      </div>
      <div
        aria-live="off"
        className="fixed right-4 bottom-4 z-(--layer-notice) flex items-center gap-2 rounded-lg border border-border bg-surface p-2 shadow-lg"
        data-testid="notice"
        role="status"
      >
        <span>{notice}</span>
        <Button onClick={() => setNotice("The write was refused again.")}>Retry</Button>
        <button className="invisible" type="button">
          Not visible
        </button>
        <button disabled tabIndex={0} type="button">
          Disabled
        </button>
        <fieldset disabled>
          <button type="button">In a disabled group</button>
        </fieldset>
        <Button onClick={() => setNotice("The write was dropped.")}>Discard</Button>
        <label>
          <input name="when" type="radio" /> Now
        </label>
        <label>
          <input defaultChecked name="when" type="radio" /> Later
        </label>
      </div>
    </div>
  );
}
