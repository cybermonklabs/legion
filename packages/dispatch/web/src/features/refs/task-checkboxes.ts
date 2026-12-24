export function drawTaskCheckboxes(root: HTMLElement): void {
  for (const item of root.querySelectorAll<HTMLLIElement>('li[data-item-type="task"]')) {
    const paragraph = item.firstElementChild;
    if (paragraph === null) {
      continue;
    }
    const box = document.createElement("input");
    box.type = "checkbox";
    box.disabled = true;
    box.setAttribute("data-markdown-task-checkbox", "");
    box.defaultChecked = item.getAttribute("data-checked") === "true";
    paragraph.prepend(box);
  }
}
