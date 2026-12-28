from pathlib import Path
import re
import sys

text = Path(sys.argv[1]).read_text()
match = re.search(r'single_version_override\(\s*module_name = "rules_go",\s*patch_strip = 1,\s*patches = \[(.*?)\],\s*version = "0\.65\.0",\s*\)', text, re.S)
if match is None:
    raise ValueError('UNKNOWN: no pinned rules_go 0.65.0 override list')
paths = [line.strip().strip(',').strip('"').removeprefix('//').replace(':', '/') for line in match[1].splitlines() if line.strip()]
if paths[:2] != ['patches/rules_go-action-memory.patch', 'patches/rules_go-case-cap.patch'] or len(paths) <= 2:
    raise ValueError(f'Unexpected/empty patch list: {paths}')
print('\n'.join(paths[2:]))
