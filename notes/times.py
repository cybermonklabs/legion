import sys,tarfile,re,xml.etree.ElementTree as ET
arch,pat=sys.argv[1],re.compile(sys.argv[2])
with tarfile.open(arch) as t:
    for m in t:
        if not m.isfile() or not m.name.endswith(('test.xml','test.log')): continue
        b=t.extractfile(m).read().decode('utf8','replace')
        where=re.search(r'store_test_shard_\d+|[^/]+/test\.(?:xml|log)$',m.name).group(0)
        if m.name.endswith('.xml'):
            for x in re.finditer(r'<testcase\b[^>]*>',b):
                n=re.search(r'\bname="([^"]*)"',x.group(0)); d=re.search(r'\btime="([^"]*)"',x.group(0))
                if n and '/' not in n.group(1) and pat.search(n.group(1)): print('xml',where,n.group(1),d and d.group(1))
        else:
            for x in re.finditer(r'(?m)^--- (\w+): (\S+) \(([\d.]+)s\)',b):
                if pat.search(x.group(2)): print('log',where,x.group(1),x.group(2),x.group(3))
