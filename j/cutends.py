import sys
p=sys.argv[1]; s=open(p).read()
a="""	for name := range droppedTables {
		if _, walked := classes[name]; !walked {
			leaving = append(leaving, name)
		}
	}
"""
assert s.count(a)==1
open(p,'w').write(s.replace(a,''))
