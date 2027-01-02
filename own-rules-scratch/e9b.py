from ed import *
# typed uploads: rows shared with the companion
s=func('typed_upload_test.go','TestAnUploadThatChangesTypedTextGivesItsBlockAnotherID')
i=s.index('	for _, row := range []struct {'); j=s.index('	}{\n',i); k=s.index('	} {\n		t.Run(',j)
fields=s[s.index('\n',i)+1:j]; rows=s[j+4:k]
new='type changedTypedUpload struct {\n'+fields.replace('\t\t','\t')+'}\n\nfunc changedTypedUploads() []changedTypedUpload {\n\treturn []changedTypedUpload{\n'+rows[1:] .rstrip('\t')+'\t}\n}\n\n'+s[:i]+'	for _, row := range changedTypedUploads() {\n'+s[k+4:]
setfunc('typed_upload_test.go','TestAnUploadThatChangesTypedTextGivesItsBlockAnotherID',new)
