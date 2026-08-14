# GDR CLI changelog

## 0.2.0
- Push negotiates which SHA-256 objects are missing before upload.
- Missing objects are uploaded in bounded batches instead of one huge JSON request.
- Objects larger than 2 MiB are uploaded individually as raw binary requests.
- Push prints upload progress.
- Non-JSON server responses now include HTTP/content-type diagnostics.
