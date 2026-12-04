# Authorino Operator

This is the Helm Chart to install the official Authorino Kubernetes Operator

## Installation

```sh
helm repo add kuadrant https://kuadrant.io/helm-charts/ --force-update
helm install \
 authorino-operator kuadrant/authorino-operator \
 --create-namespace \
 --namespace authorino-system
```

### Parameters

| Name                          | Description                                                       | Default                                                               |
|-------------------------------|-------------------------------------------------------------------|-----------------------------------------------------------------------|
| `controllerManager.resources` | Resource requests and limits for the authorino-operator manager container | `{"limits":{"cpu":"200m","memory":"300Mi"},"requests":{"cpu":"200m","memory":"200Mi"}}` |

The defaults are generated from `config/manager/manager.yaml` by `make helm-build`.

## Usage

Read the documentation and user guides in the [Getting Started guide](https://github.com/Kuadrant/authorino/blob/main/docs/getting-started.md).
