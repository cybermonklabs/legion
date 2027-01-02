import sys; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
ed('alignment_oracle_test.go',
('''				if !written || len(children) == 0 || children[0].Type != "paragraph" {
''','''				if item.kind != 'i' || !written || len(children) == 0 || children[0].Type != "paragraph" {
'''),
('''				setListSpread(item, Some(len(item.Children) > 1))
			}
			blocks = append(blocks, list)
		}
''','''				setListSpread(item, Some(len(item.Children) > 1))
			}
			blocks = append(blocks, list)
		default:
			return nil, false
		}
'''))
