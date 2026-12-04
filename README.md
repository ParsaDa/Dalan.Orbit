# dalan-orbit

A small launcher that runs [Dalan](https://github.com/ParsaDa/Dalan) on a platform that only builds from git (Flux-Orbit).

Orbit builds this tiny Go program. On start it downloads the official Dalan release for the machine's CPU (with Xray, the geo files and the other helpers inside), checks it against the release's published SHA-256, installs it under `/app`, moves the panel to an internal port and puts a front door on the public port that sends each request to the panel, the subscription server or an Xray inbound.

## Orbit settings

| Variable | Meaning | Default |
|---|---|---|
| App Port (Orbit) | Must equal `PUBLIC_PORT` | |
| `PUBLIC_PORT` | Port the front door listens on | `2053` |
| `PANEL_PATH` | Secret path of the panel, for example `/my-secret/` | `/` |
| `INBOUNDS` | `path=port` pairs, one per Xray inbound, for example `/zedone/=20868,/zedone2/=20869` | `/zedone/=20868` |
| `DALAN_VERSION` | A release tag to pin, for example `v0.7.7` | latest |
| `DALAN_ADMIN_USER`, `DALAN_ADMIN_PASSWORD` | Panel login, set on every start; both or neither | `admin` / `admin` on the first start only |

A fresh download also runs `x-ui install-engines`, so BackPack and Rakhsh are there for tunnels; this server has no shell to do it by hand. To make it a node of another panel, use **Join a main panel** on the panel's Nodes page (Dalan 0.7.8 or newer).

In the panel, an inbound must use the same port and WebSocket path as its `INBOUNDS` entry.

The first start (no database yet) creates the login `admin` / `admin`; change it in the panel's settings. A later start keeps the password you chose, unless both variables are set, which resets the login to them every time.

Data (the database and logs) is under `/app/data`; keep that folder on a persistent volume or every deploy starts empty.

## Develop

`go test ./...` runs the checksum, path-safety, architecture and routing tests.
