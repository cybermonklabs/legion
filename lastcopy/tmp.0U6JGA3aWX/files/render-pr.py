from pathlib import Path
root = Path(__file__).parent
before = set((root / 'baseline-file.txt').read_text().splitlines())
after = set((root / 'head-file.txt').read_text().splitlines())
freed = sorted(before - after)
assert not (after-before) and len(freed) == 80, (len(before),len(after),len(freed))
text = (root / 'model-pr-body.md').read_text()
text += '\n<details>\n<summary>The 80 labels that no longer reach model.go</summary>\n\n```text\n'+'\n'.join(freed)+'\n```\n\n</details>\n'
(root/'model-pr-final.md').write_text(text)
