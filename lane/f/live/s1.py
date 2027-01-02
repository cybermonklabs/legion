"""drop-observations and drop-live-legion both rewrite one unreleased fragment."""
import re
F='packages/envoy/.changes/unreleased/legion-board-of-hidden-issues.yaml'
def joined(text,main):
    body=('  The Legion board of a project and `GET /api/v2/legion/admission-blocks` name and count no issue, ask or project that the\n'
          '  reader may not see. A card that only a hidden issue blocks still\n'
          '  says that it is blocked, and a card keeps a priority that it takes from a hidden issue, with `priority_from` null.\n'
          "  A reader who does not see every project gets none of the settings that a project's daemon reports: `settings` is empty on the\n"
          '  board.\n')
    new,n=re.subn(r'(?ms)^body: >-\n.*^(?=time: )',lambda m:'body: >-\n'+body,text,count=1)
    assert n==1 and 'kind: Fixed\n' in new and not re.search(r'^(<<<<<<<|=======|>>>>>>>)',new,re.M), 'this fragment changed again: read it'
    return new
SOLVE={F:joined}
