from pathlib import Path
from contextlib import redirect_stdout
import io, os, sys, tempfile
root=Path(__file__).parent
body=root/'model-pr-review-final.md'
with tempfile.TemporaryDirectory(dir=root) as temp:
    loc=Path(temp)
    for arm, source in [('base','baseline.xml'), ('head','head.xml'), ('review.md',body.name)]:
        os.link(root/source, loc/(arm+'.xml' if arm!='review.md' else arm))
    program=body.read_text().split('<<\'PY\'\n',1)[1].split('\nPY\n',1)[0]
    sys.argv=['repro',str(loc)]
    output=io.StringIO()
    with redirect_stdout(output):
        exec(compile(program,'review.md:reproduction','exec'),{})
    lines=output.getvalue().splitlines()
    assert lines[:4]==['base file 341','base library 326','head file 261','head library 245'] and len(lines[4:])==80, lines[:4]
    print('\n'.join(lines[:4]),'and 80 exact freed labels')
