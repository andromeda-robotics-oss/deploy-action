# LiveKit Cloud Agents GitHub Plugin

A GitHub Action for creating, deploying, and getting the status of LiveKit Cloud Agents.

## Usage

### Manually Create a New Agent or Deploy a new version

The create or deploy operations in this workflow are triggered manually and requires a working directory input.
**Automatic Deployment**: When creating a new agent, a deployment happens automatically. You do **not** need to manually call the deploy operation after creation.

```yaml
name: Create or Deploy LiveKit Cloud Agent Manually
on:
  workflow_dispatch:
    inputs:
      working_directory:
        description: 'Working directory for the agent'
        required: true
        type: string
        default: '.'
      operation:
        description: 'Which operation to run'
        required: true
        type: choice
        options:
          - create
          - deploy
        default: 'create'

jobs:
  create-agent:
    runs-on: ubuntu-latest
    environment: ${{ github.event.inputs.working_directory }}
    if: github.event.inputs.operation == 'create'
    concurrency:
      group: ${{ github.workflow }}-${{ github.ref }}
      cancel-in-progress: true
    permissions:
      contents: write
      pull-requests: write
      actions: read
    
    steps:
      - uses: actions/checkout@v4
      
      - name: Create LiveKit Cloud Agent
        id: livekit
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
          SECRET_LIST: ${{ secrets.SECRET_LIST }}
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        with:
          OPERATION: create
          WORKING_DIRECTORY: ${{ github.event.inputs.working_directory }}
      - name: Create Pull Request # create a pull request to add the newly created livekit.toml
        uses: peter-evans/create-pull-request@v7
        with:
          add-paths: |
            ${{ github.event.inputs.working_directory }}/livekit.toml
          token: ${{ secrets.GITHUB_TOKEN }}
          branch: cloud-agent-${{ github.run_id }}
          title: "Add LiveKit agent config"
          commit-message: "Add LiveKit agent config"
          body: |
            This PR adds the LiveKit agent configuration

          base: main
          delete-branch: true
      - name: Checkout PR branch
        uses: actions/checkout@v4
        with:
          ref: cloud-agent-${{ github.run_id }}
      - name: Status Check # block until the agent is in the 'Running' state
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
        with:
          OPERATION: status-retry
          WORKING_DIRECTORY: ${{ github.event.inputs.working_directory }}
          TIMEOUT: 5m
  deploy-agent:
    runs-on: ubuntu-latest
    environment: ${{ github.event.inputs.working_directory }}
    if: github.event.inputs.operation == 'deploy'
    concurrency:
      group: ${{ github.workflow }}-${{ github.ref }}
      cancel-in-progress: true

    steps:
      - uses: actions/checkout@v4

      - name: Deploy LiveKit Cloud Agent
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
          SECRET_LIST: ${{ secrets.SECRET_LIST }}
        with:
          OPERATION: deploy
          WORKING_DIRECTORY: ${{ github.event.inputs.working_directory }}
```

### Deploy an Existing Agent on a file change

```yaml
name: Deploy test-agent on changes
on:
  push:
    branches:
      - main
    paths:
      - 'test-agent/**'
      - '!test-agent/livekit.toml'
      - '!test-agent/README.md'
      - '!test-agent/**/*.md'

jobs:
  deploy:
    runs-on: ubuntu-latest
    environment: test-agent
    concurrency:
      group: ${{ github.workflow }}-test-agent
      cancel-in-progress: true

    steps:
      - uses: actions/checkout@v4

      - name: Deploy LiveKit Cloud Agent
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
          SECRET_LIST: ${{ secrets.SECRET_LIST }}
        with:
          OPERATION: deploy
          WORKING_DIRECTORY: test-agent
```

### Check Agent Status

```yaml
name: Monitor Agent Status
on:
  schedule:
    - cron: '*/30 * * * *'  # Every 30 minutes

jobs:
  check-status:
    runs-on: ubuntu-latest
    concurrency:
      group: ${{ github.workflow }}-${{ github.ref }}
      cancel-in-progress: true
    
    steps:
      - uses: actions/checkout@v4
      
      - name: Check Agent Status
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
        with:
          OPERATION: status
          SLACK_TOKEN: ${{ secrets.SLACK_BOT_TOKEN }}
          SLACK_CHANNEL: "#monitoring"
```

### Check Agent Status with Retry until timeout or status == Running
```yaml
      - name: Status Check
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
        with:
          OPERATION: status-retry
          WORKING_DIRECTORY: ${{ github.event.inputs.working_directory }}
          TIMEOUT: 5m
```

### Deployments

An agent can have non-production deployments (for example `preview` or `dev`) alongside production, the same as `lk agent deploy --deployment`. Set `DEPLOYMENT` to target one:

| Operation | With `DEPLOYMENT` empty / `production` | With `DEPLOYMENT: <name>` |
|-----------|----------------------------------------|---------------------------|
| `deploy` | Deploys production | Deploys (or creates) the `<name>` deployment |
| `status`, `status-retry` | Checks that production is `Running` | Checks that `<name>` is `Running` |
| `promote` | Error | Promotes the `<name>` image to production |
| `delete` | Deletes the **entire agent**, including all deployments | Deletes only the `<name>` deployment |
| `create` | Creates the agent in production | Ignored; agents are always created in production |

```yaml
      - name: Deploy preview
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
          SECRET_LIST: ${{ secrets.SECRET_LIST }}
        with:
          OPERATION: deploy
          DEPLOYMENT: preview
          WORKING_DIRECTORY: test-agent

      - name: Promote preview to production
        uses: livekit/deploy-action@v2
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
        with:
          OPERATION: promote
          DEPLOYMENT: preview
          WORKING_DIRECTORY: test-agent
```

### Deploy a Docker image archive

Set `IMAGE_TAR` to a Docker archive (for example, from `docker save`) already
present in the checked-out workspace. The path is relative to the workspace,
not `WORKING_DIRECTORY`; that directory still supplies `livekit.toml`.
Archive deployment supports `OPERATION: deploy` to production only. Other
operations and non-production deployments are rejected before remote calls.
Without `IMAGE_TAR`, create and deploy keep the upstream source-build path.

For a recoverable production upload, also set `REPORT_PATH` to a new file path
relative to the workspace. Before uploading, the action records the agent ID,
dispatch name, previous build and a unique `publication_id` there. Deploy succeeds
only once that publication's exact build is ready under the original dispatch name.
In this mode a separate `status-retry` step is unnecessary.

Later steps can reuse the same target, credentials and receipt. `inspect-publication`
reads the serving build and records `agent_state` without changing LiveKit.
`restore-publication` restores the previous build only after checking that the
current build belongs to this upload. Keep the receipt even when deploy fails:
the server may have accepted an upload whose response never reached the runner.
Serialize writers for each agent; LiveKit has no atomic compare-and-rollback API.

```yaml
      - name: Deploy prebuilt image
        id: deploy
        uses: andromeda-robotics-oss/deploy-action@<commit>
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
        with:
          OPERATION: deploy
          WORKING_DIRECTORY: agent
          IMAGE_TAR: artifacts/agent.tar
          ATTRIBUTES: '{"commit":"${{ github.sha }}"}'
      - name: Wait for this version
        uses: andromeda-robotics-oss/deploy-action@<commit>
        env:
          LIVEKIT_URL: ${{ secrets.LIVEKIT_URL }}
          LIVEKIT_API_KEY: ${{ secrets.LIVEKIT_API_KEY }}
          LIVEKIT_API_SECRET: ${{ secrets.LIVEKIT_API_SECRET }}
        with:
          OPERATION: status-retry
          WORKING_DIRECTORY: agent
          VERSION: ${{ steps.deploy.outputs.build-version }}
          TIMEOUT: 10m
```

`ATTRIBUTES` must be a JSON object with string values. It is forwarded on source
create/deploy and archive pushes. Supplied archive secrets are merged into the
existing agent secrets without overwriting unspecified secrets.

`build-version` is emitted only after a successful archive push and contains the
server-generated version tag. Source builds do not emit this output because the
SDK does not return their build version. `VERSION` affects only status checks:
every region of the selected deployment must be `Running`, report exactly that
version, and have at least one replica and at least `min_replicas` replicas.
Without `VERSION`, the upstream status-only check is preserved. `TIMEOUT` retains
its upstream behavior: it controls status-retry, not deployment duration.

## Inputs

| Input | Description | Required | Default |
|-------|-------------|----------|---------|
| `OPERATION` | Operation to perform (`create`, `deploy`, `promote`, `status`, `status-retry`, `delete`) | Yes | `status` |
| `DEPLOYMENT` | Agent deployment to target. Empty or `production` targets production. See [Deployments](#deployments). | No | `""` |
| `REGION` | Region to deploy the agent to. If empty defaults to the nearest LiveKit Cloud region. | No | `""` |
| `WORKING_DIRECTORY` | Directory containing the agent configuration | No | `.` |
| `SLACK_TOKEN` | Slack Bot Token for sending notifications | No | - |
| `SLACK_CHANNEL` | Slack channel to send notifications to (e.g., `#general`) | No | - |
| `TIMEOUT` | Timeout for the status-retry check | No | 5m |
| `IMAGE_TAR` | Docker archive path relative to the workspace; production deploy only | No | `""` |
| `ATTRIBUTES` | JSON object of string version attributes for create/deploy | No | `""` |
| `VERSION` | Exact version and ready replicas required by status/status-retry | No | `""` |

## Environment Variables

### Required LiveKit Configuration

These can be set either as direct environment variables or as secrets with `SECRET_` prefix:

- `LIVEKIT_URL` - Your LiveKit Cloud URL
- `LIVEKIT_API_KEY` - Your LiveKit Cloud API Key  
- `LIVEKIT_API_SECRET` - Your LiveKit Cloud API Secret

### Agent Secrets

Pass any number of secrets to your agent by setting the `SECRET_LIST` var with a comma separated list in your workflow:

```yaml
  OPENAI_API_KEY=${{key}},AUTH_TOKEN=${{token}}
  # Add as many secrets as needed...
```


## Concurrency Control

All workflows should use concurrency control to prevent multiple operations on the same agent:

```yaml
concurrency:
  group: ${{ github.workflow }}-${{ github.ref }}
  cancel-in-progress: true
```

## Permissions

The create operation performs git commits and pushes, so workflows need proper permissions:

```yaml
permissions:
  contents: write
  pull-requests: write
  actions: read
```

And the checkout action should include the token:

```yaml
- uses: actions/checkout@v4
  with:
    token: ${{ secrets.GITHUB_TOKEN }}
```

## Release

The upstream release version lives in `VERSION` and is used by the Makefile.
This fork's composite action reads its complete container reference from `IMAGE`,
which accepts either a GHCR SHA tag or a digest-pinned reference.

The publishing workflow runs tests, vet, and builds for pull requests. Only main
branch pushes or manual runs on main publish
`ghcr.io/andromeda-robotics-oss/deploy-action:sha-<full-commit-sha>` using `GITHUB_TOKEN`
with `packages: write`. It does not publish a mutable `latest` tag. After the first
publish, replace the bootstrap `IMAGE` reference with the published SHA tag or,
preferably, `ghcr.io/andromeda-robotics-oss/deploy-action@sha256:<digest>`.

**GHCR visibility is separate from repository visibility.** A newly published
package is private by default; the workflow does not make it public. A package
administrator must use the organization's Packages page, select `deploy-action`,
then Package settings → Change visibility → Public. Only then can the composite
action pull the image anonymously. The source label links the package to this
repository for permissions; it does not change package visibility. Organization
package-creation policy must also permit publication.

This project shares the same **major** and **minor** version as server-sdk-go for compatibility. The deploy-action must always import server-sdk-go with matching major and minor versions.

| valid | deploy-action | server-sdk-go | server constraint | explanation
✅	| 2.12.2 | 2.12.2 | >= 2.12.0 | minor/major version match
✅	| 2.12.5 | 2.12.2 | >= 2.12.0 | patch version ahead
❌	| 2.13.2 | 2.12.2 | >= 2.12.0 | minor version ahead
❌	| 3.12.2 | 2.12.2 | >= 2.12.0 | major version ahead
