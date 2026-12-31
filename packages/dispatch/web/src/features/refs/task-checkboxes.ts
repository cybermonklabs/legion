export function drawTaskCheckboxes(root: HTMLElement): void {
  for (const item of root.querySelectorAll<HTMLLIElement>('li[data-item-type="task"]')) {
    const paragraph = item.firstElementChild;
    if (paragraph === null) {
      continue;
    }
    // biome-ignore lint/plugin/native-control: the box of a task in rendered Markdown, a part of the text that nobody can press
    const box = document.createElement("input");
    box.type = "checkbox";
    box.disabled = true;
    box.setAttribute("data-markdown-task-checkbox", "");
    box.defaultChecked = item.getAttribute("data-checked") === "true";
    paragraph.prepend(box);
  }
}
