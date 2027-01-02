export function escapeLineStart(text: string): string {
  if (/^(-{3,}|=+)\s*$/.test(text)) return `\\${text}`;
  return text
    .replace(/^(#{1,6}(?=\s|$)|>|[-+](?=\s|$)|:::)/, "\\$1")
    .replace(/^(\d{1,9})([.)])(?=\s|$)/, "$1\\$2");
}

export function escapeMarkdownText(text: string): string {
  const word = /[\p{L}\p{N}]/u;
  let out = "";
  for (let index = 0; index < text.length; index += 1) {
    const char = text.charAt(index);
    if (char === "_") {
      const intraword = word.test(text.charAt(index - 1)) && word.test(text.charAt(index + 1));
      out += intraword ? "_" : "\\_";
    } else if ("\\`*[]~".includes(char)) {
      out += `\\${char}`;
    } else if (char === "<" && /[A-Za-z/!?]/.test(text.charAt(index + 1))) {
      out += "\\<";
    } else if (char === "&" && /^#?[A-Za-z0-9]+;/.test(text.slice(index + 1))) {
      out += "\\&";
    } else {
      out += char;
    }
  }
  return out;
}
