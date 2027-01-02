import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
ed('attribute_encodings_test.go',('''	table, err := parseAttributeMarkdown("| a |\\n| - |\\n| 1 |\\n", "attribute-capture-table")
	if err != nil {
		t.Fatal(err)
	}
''','''	minted := 0
	table := recordedWithIDs(t, "| a |\\n| - |\\n| 1 |\\n", func() string {
		minted++
		return fmt.Sprintf("attribute-capture-table-%06d", minted)
	})
'''))
