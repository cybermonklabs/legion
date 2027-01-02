import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
ed('image_links_test.go',('leaves %q, want 2 and the blocks of %q", links, unlinked.Children, want)','leaves\\n%s\\nwant 2 and the blocks of %q", links, described(unlinked), want)'),
('holds %q afterwards, want the blocks of %q", tree.Children, markdown)','holds afterwards\\n%s\\nwant the blocks of %q", described(tree), markdown)'))
