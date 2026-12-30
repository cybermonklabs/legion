import {
  Button,
  Combobox,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  Dialog,
  DialogClose,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  Field,
  Input,
  NOTICE_LAYER,
} from "@legion/design/ui";
import { useState } from "react";

export const title = "Dialog keys";

const OWNERS = ["Ada", "Grace"];

export function Page() {
  const [notice, setNotice] = useState("A write was refused.");
  return (
    <div className="flex max-w-md flex-col items-start gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <Button>Page button</Button>
      <Dialog>
        <DialogTrigger>Open dialog</DialogTrigger>
        <DialogPopup aria-label="Rename">
          <DialogTitle>Rename</DialogTitle>
          <Field label="Name">
            <Input />
          </Field>
          <Combobox inline items={OWNERS}>
            <ComboboxInput aria-label="Owner" />
            <ComboboxPopup>
              <ComboboxList aria-label="Owners">
                {(owner: string) => (
                  <ComboboxItem key={owner} value={owner}>
                    {owner}
                  </ComboboxItem>
                )}
              </ComboboxList>
            </ComboboxPopup>
          </Combobox>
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
        className={`fixed right-4 bottom-4 ${NOTICE_LAYER} flex items-center gap-2 rounded-lg border border-border bg-surface p-2 shadow-lg`}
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
