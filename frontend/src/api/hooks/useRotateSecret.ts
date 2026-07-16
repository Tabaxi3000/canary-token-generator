// ===================
// useRotateSecret.ts
// ===================

import { useMutation } from '@tanstack/react-query'
import { z } from 'zod'
import { apiPost } from '../client'

const MANAGE_PATH_PREFIX = '/m/'

export const rotateSecretResponseSchema = z.object({
  webhook_secret: z.string(),
})

export type RotateSecretResponse = z.infer<typeof rotateSecretResponseSchema>

export function useRotateSecret() {
  return useMutation<RotateSecretResponse, Error, string>({
    mutationFn: (manageId) =>
      apiPost(
        `${MANAGE_PATH_PREFIX}${encodeURIComponent(manageId)}/rotate-secret`,
        {},
        rotateSecretResponseSchema
      ),
  })
}
