# Hot storage

A sample hot storage service written in Go. It stores the hot key share of each device, encrypted with AES-256-GCM, and serves the API described in [`hot_storage.yaml`](../docs/public/swagger/hot_storage.yaml).

The source is in [`sample/`](sample). `docker compose` builds and runs it with the rest of the stack, as the [repository README](../README.md) describes.

Run the tests:

```bash
cd sample
go test -race ./...
```
